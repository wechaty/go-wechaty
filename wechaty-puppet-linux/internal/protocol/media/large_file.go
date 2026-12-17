package media

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const (
	largeBlocksPerGroup = 128
	largeMaxBlocks      = 1025
	largeMaxUploadToken = 32 * 1024
)

// NewPreparedLargeUpload encrypts a large file (>25 MiB, <=512 MiB) for the
// multiphase safe CDN upload protocol (MediaLargeFile = 7).
func NewPreparedLargeUpload(raw []byte, fileName, destination string) (*PreparedUpload, error) {
	if len(raw) <= MaxNativeUploadBytes || len(raw) > MaxLargeFileBytes {
		return nil, errors.New("unsupported large-file size")
	}
	key := make([]byte, 16)
	fileKey := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if _, err := rand.Read(fileKey); err != nil {
		return nil, err
	}
	kind := MediaFile
	if len(raw) > MaxTransferBytes {
		kind = MediaLargeFile
	}
	// Files between MaxNativeUploadBytes+1 and MaxTransferBytes use kind=5
	// on the large-file multiphase endpoint per upstream large_file.rs.
	if kind == MediaFile {
		return prepareLargeRangeUpload(raw, kind, fileName, destination, key, hex.EncodeToString(fileKey))
	}
	return PrepareUpload(raw, MediaLargeFile, fileName, destination, key, hex.EncodeToString(fileKey))
}

func prepareLargeRangeUpload(raw []byte, kind MediaKind, fileName, destination string, key []byte, fileKey string) (*PreparedUpload, error) {
	if err := validUploadName(fileName); err != nil {
		return nil, err
	}
	if _, err := EncryptRecipient(destination); err != nil {
		return nil, err
	}
	encrypted, err := EncryptECB(raw, key)
	if err != nil {
		return nil, err
	}
	digest := md5.Sum(raw)
	strong := sha256.Sum256(raw)
	return &PreparedUpload{
		Kind:           kind,
		AESKey:         append([]byte(nil), key...),
		FileKey:        fileKey,
		Encrypted:      encrypted,
		PlaintextBytes: uint32(len(raw)),
		MD5:            hex.EncodeToString(digest[:]),
		SHA256:         hex.EncodeToString(strong[:]),
		FileName:       fileName,
		Destination:    destination,
	}, nil
}

// UploadLargeFile executes the 4-phase native large-file CDN upload protocol
// (apply → uploadblock → fin → complete) verbatim from upstream large_file.rs.
func UploadLargeFile(ctx context.Context, p Poster, config wire.CDNConfig, prepared *PreparedUpload, taskID uint64) (UploadedFile, error) {
	if prepared == nil || taskID == 0 || len(prepared.Encrypted) < MaxTransferBytes ||
		config.Location == nil || len(prepared.AESKey) != 16 || len(prepared.FileKey) != 32 {
		return UploadedFile{}, errors.New("unsupported large-file upload profile")
	}
	if prepared.Kind != MediaFile && prepared.Kind != MediaLargeFile && prepared.Kind != MediaVideo {
		return UploadedFile{}, errors.New("unsupported large-file upload kind")
	}
	total := uint64(len(prepared.Encrypted))
	var seq uint32
	sendPhase := func(phase string, extra CdnFields) (CdnFields, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		seq++
		fields := largeCommonFields(config, prepared, taskID, seq)
		for k, v := range extra {
			fields[k] = v
		}
		path := fmt.Sprintf("/cdn/%d/%d/%d/%s", config.UIN, seq, uint64(prepared.Kind), phase)
		reply, err := p.Post(ctx, path, fields)
		if err != nil {
			return nil, err
		}
		if err := validateLargeReply(reply, seq, config.Version); err != nil {
			return nil, err
		}
		return reply, nil
	}

	// Phase 1: apply
	recipient, err := EncryptRecipient(prepared.Destination)
	if err != nil {
		return UploadedFile{}, err
	}
	apply := CdnFields{
		"apptype":      []byte("1"),
		"chatnum":      []byte("1"),
		"reqtype":      []byte("0"),
		"type":         []byte(strconv.FormatUint(uint64(prepared.Kind), 10)),
		"prepare":      []byte("0"),
		"num":          []byte("1"),
		"type_0":       []byte(strconv.FormatUint(uint64(prepared.Kind), 10)),
		"cpr_0":        []byte("0"),
		"size_0":       []byte(strconv.FormatUint(total, 10)),
		"rawsize_0":    []byte(strconv.FormatUint(uint64(prepared.PlaintextBytes), 10)),
		"format_0":     []byte("0"),
		"chatid":       []byte(recipient),
		"rawfilemd5_0": []byte(prepared.MD5),
	}
	if ext := fileExtension(prepared.FileName); ext != "" {
		apply["ext_0"] = []byte(ext)
	}
	applyReply, err := sendPhase("apply", apply)
	if err != nil {
		return UploadedFile{}, err
	}
	hit, err := cdnInteger(applyReply, "hit")
	if err != nil || hit != 0 {
		return UploadedFile{}, errors.New("large-file cache hits require unsupported key recovery")
	}
	for k, want := range map[string]int64{
		"type":   int64(prepared.Kind),
		"num":    1,
		"type_0": int64(prepared.Kind),
		"fin_0":  0,
	} {
		if v, err := cdnInteger(applyReply, k); err != nil || v != want {
			return UploadedFile{}, errors.New("unsupported large-file apply result")
		}
	}
	blockSizeVal, err := cdnInteger(applyReply, "blocksize_0")
	if err != nil || (blockSizeVal != 512*1024 && blockSizeVal != 1024*1024) {
		return UploadedFile{}, errors.New("unsupported large-file block size")
	}
	blockSize := int(blockSizeVal)
	totalBlocks := (len(prepared.Encrypted) + blockSize - 1) / blockSize
	if totalBlocks == 0 || totalBlocks > largeMaxBlocks {
		return UploadedFile{}, errors.New("unsupported large-file block count")
	}
	upinfo, err := largeOpaqueField(applyReply, "upinfo_0", largeMaxUploadToken)
	if err != nil {
		return UploadedFile{}, err
	}

	// Phase 2: uploadblock
	etags := make([][]byte, totalBlocks)
	var acknowledged uint64
	for blockIdx := 0; blockIdx < totalBlocks; blockIdx++ {
		start := blockIdx * blockSize
		end := start + blockSize
		if end > len(prepared.Encrypted) {
			end = len(prepared.Encrypted)
		}
		chunk := prepared.Encrypted[start:end]
		sum := md5.Sum(chunk)
		blk := CdnFields{
			"alreadyupsize": []byte(strconv.FormatUint(acknowledged, 10)),
			"alreadyupbit":  largeAlreadyUpBitmap(etags, blockIdx),
			"upinfo":        append([]byte(nil), upinfo...),
			"offset":        []byte(strconv.Itoa(start)),
			"blockmd5":      []byte(hex.EncodeToString(sum[:])),
			"blockdata":     append([]byte(nil), chunk...),
		}
		blkReply, err := sendPhase("uploadblock", blk)
		if err != nil {
			return UploadedFile{}, err
		}
		nextAck := acknowledged + uint64(len(chunk))
		ackOffset, err := cdnInteger(blkReply, "offset")
		finFlag, finErr := cdnInteger(blkReply, "fin")
		if err != nil || finErr != nil || uint64(ackOffset) != nextAck || finFlag != 0 {
			return UploadedFile{}, errors.New("large-file block acknowledgement mismatch")
		}
		etag, err := largeOpaqueField(blkReply, "etag", 8192)
		if err != nil {
			return UploadedFile{}, err
		}
		etags[blockIdx] = etag
		acknowledged = nextAck
	}

	// Phase 3: fin
	finFields := CdnFields{
		"upinfo":   append([]byte(nil), upinfo...),
		"blocksum": []byte(strconv.Itoa(len(etags))),
	}
	for i, etag := range etags {
		finFields["etag_"+strconv.Itoa(i)] = etag
	}
	finReply, err := sendPhase("fin", finFields)
	if err != nil {
		return UploadedFile{}, err
	}
	finishedUpinfo, err := largeOpaqueField(finReply, "upinfo", largeMaxUploadToken)
	if err != nil {
		return UploadedFile{}, err
	}

	// Phase 4: complete
	completeFields := CdnFields{
		"type":     []byte(strconv.FormatUint(uint64(prepared.Kind), 10)),
		"num":      []byte("1"),
		"upinfo_0": finishedUpinfo,
	}
	completeReply, err := sendPhase("complete", completeFields)
	if err != nil {
		return UploadedFile{}, err
	}
	fileIDRaw, err := largeOpaqueField(completeReply, "fileid", 8192)
	if err != nil || !utf8.Valid(fileIDRaw) {
		return UploadedFile{}, errors.New("invalid large-file identifier")
	}
	fileID := string(fileIDRaw)
	for _, r := range fileID {
		if unicode.IsControl(r) {
			return UploadedFile{}, errors.New("invalid large-file identifier")
		}
	}
	return UploadedFile{
		FileID: fileID,
		MD5:    prepared.MD5,
		SHA256: prepared.SHA256,
	}, nil
}

// UploadLargeFile submits one prepared large file through c.
func (c *CDNClient) UploadLargeFile(ctx context.Context, prepared *PreparedUpload, taskID uint64) (UploadedFile, error) {
	return UploadLargeFile(ctx, c, c.config, prepared, taskID)
}

func largeCommonFields(conf wire.CDNConfig, prepared *PreparedUpload, taskID uint64, seq uint32) CdnFields {
	ft := strconv.FormatUint(uint64(prepared.Kind), 10)
	fields := CdnFields{
		"ver":            []byte(strconv.FormatUint(uint64(conf.Version), 10)),
		"seq":            []byte(strconv.FormatUint(uint64(seq), 10)),
		"weixinnum":      []byte(strconv.FormatUint(uint64(conf.UIN), 10)),
		"nettype":        []byte("1"),
		"ipseq":          []byte("0"),
		"retrycnt":       []byte("0"),
		"lastretcode":    []byte("0"),
		"waitsec":        []byte("0"),
		"clientversion":  []byte(strconv.FormatUint(uint64(conf.ClientVersion), 10)),
		"taskid":         []byte(strconv.FormatUint(taskID, 10)),
		"from":           []byte("0"),
		"bizid":          []byte("1"),
		"appid":          []byte("0"),
		"filetype":       []byte(ft),
		"optype":         []byte("0"),
		"expectbizid":    []byte("0"),
		"expectappid":    []byte("0"),
		"expectfiletype": []byte(ft),
		"expectoptype":   []byte("0"),
		"frontid":        []byte(strconv.FormatUint(uint64(conf.FrontID), 10)),
		"authkey":        append([]byte(nil), conf.AuthKey...),
		"clientostype":   []byte(conf.ClientOSType),
		"filekey":        []byte(prepared.FileKey),
	}
	if conf.Location != nil {
		fields["province"] = []byte(strconv.FormatUint(uint64(conf.Location.Province), 10))
		fields["city"] = []byte(strconv.FormatUint(uint64(conf.Location.City), 10))
		fields["isp"] = []byte(strconv.FormatUint(uint64(conf.Location.ISP), 10))
	}
	return fields
}

func validateLargeReply(reply CdnFields, seq uint32, version uint32) error {
	retcode, err := cdnInteger(reply, "retcode")
	if err != nil {
		return err
	}
	if retcode != 0 {
		return &ServiceRejected{Code: retcode}
	}
	if gotSeq, err := cdnInteger(reply, "seq"); err != nil || gotSeq != int64(seq) {
		return errors.New("large-file CDN sequence mismatch")
	}
	if rawVer, ok := reply["ver"]; ok && len(rawVer) > 0 {
		if gotVer, err := cdnInteger(reply, "ver"); err != nil || gotVer != int64(version) {
			return errors.New("large-file CDN version mismatch")
		}
	}
	return nil
}

func largeOpaqueField(reply CdnFields, key string, maxBytes int) ([]byte, error) {
	raw, ok := reply[key]
	if !ok || len(raw) == 0 || len(raw) > maxBytes {
		return nil, errors.New("missing or invalid large-file field " + key)
	}
	return append([]byte(nil), raw...), nil
}

func largeAlreadyUpBitmap(acknowledged [][]byte, blockIndex int) []byte {
	group := blockIndex / largeBlocksPerGroup
	firstGroup := 0
	if group >= 2 {
		firstGroup = group - 2
	}
	groups := group - firstGroup + 1
	firstBlock := firstGroup * largeBlocksPerGroup
	limit := firstBlock + groups*largeBlocksPerGroup
	if limit > len(acknowledged) {
		limit = len(acknowledged)
	}
	bitmap := make([]byte, groups*16)
	for offset := 0; offset < limit-firstBlock; offset++ {
		if acknowledged[firstBlock+offset] != nil {
			bitmap[offset/8] |= 1 << uint(offset%8)
		}
	}
	return bitmap
}
