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
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

// MediaKind selects the native CDN file type.
type MediaKind uint8

const (
	// MediaOriginal is an original image.
	MediaOriginal MediaKind = 1
	// MediaStandard is a standard image.
	MediaStandard MediaKind = 2
	// MediaThumbnail is an image thumbnail.
	MediaThumbnail MediaKind = 3
	// MediaVideo is a video.
	MediaVideo MediaKind = 4
	// MediaFile is an ordinary attachment.
	MediaFile MediaKind = 5
	// MediaLargeFile is a multiphase large-file attachment (>25 MiB).
	MediaLargeFile MediaKind = 7
)

const uploadChunkBytes = 65536

// PreparedUpload is one encrypted native CDN upload. AESKey, FileKey and
// Encrypted are secret account material.
type PreparedUpload struct {
	Kind           MediaKind
	AESKey         []byte
	FileKey        string
	Encrypted      []byte
	PlaintextBytes uint32
	MD5            string
	SHA256         string
	FileName       string
	Destination    string
}

// UploadedFile is one fully correlated CDN upload result.
type UploadedFile struct {
	FileID string
	MD5    string
	SHA256 string
}

// NewPreparedUpload encrypts one ordinary file with fresh upload material.
func NewPreparedUpload(raw []byte, fileName, destination string) (*PreparedUpload, error) {
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	fileKey := make([]byte, 16)
	if _, err := rand.Read(fileKey); err != nil {
		return nil, err
	}
	return PrepareUpload(raw, MediaFile, fileName, destination, key, hex.EncodeToString(fileKey))
}

// PrepareUpload encrypts one file with caller-owned durable material.
func PrepareUpload(raw []byte, kind MediaKind, fileName, destination string, key []byte, fileKey string) (*PreparedUpload, error) {
	maxPlain := MaxNativeUploadBytes
	switch kind {
	case MediaFile, MediaOriginal, MediaThumbnail, MediaVideo:
	case MediaLargeFile:
		maxPlain = MaxLargeFileBytes
	default:
		return nil, errors.New("unsupported upload")
	}
	if len(raw) == 0 || len(raw) > maxPlain {
		return nil, errors.New("unsupported upload")
	}
	if err := validUploadName(fileName); err != nil {
		return nil, err
	}
	if _, err := EncryptRecipient(destination); err != nil {
		return nil, err
	}
	if len(key) != 16 || len(fileKey) != 32 {
		return nil, errors.New("invalid upload material")
	}
	if _, err := hex.DecodeString(fileKey); err != nil {
		return nil, errors.New("invalid upload material")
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

func validUploadName(value string) error {
	if value == "" || len(value) > 255 || value == "." || value == ".." ||
		strings.ContainsAny(value, `/\`) || !utf8.ValidString(value) {
		return errors.New("invalid upload filename")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.New("invalid upload filename")
		}
	}
	return nil
}

// ServiceRejected reports a verified non-zero CDN upload retcode. The CDN
// rejected this upload; no message was submitted.
type ServiceRejected struct {
	Code int64
}

// Error implements error.
func (e *ServiceRejected) Error() string {
	return fmt.Sprintf("CDN upload rejected with code %d", e.Code)
}

// Poster performs one context-bounded CDN field exchange.
type Poster interface {
	Post(context.Context, string, CdnFields) (CdnFields, error)
}

// Upload encrypts and submits prepared chunks through p. The context bounds
// every chunk exchange and is checked between chunks.
func Upload(ctx context.Context, p Poster, config wire.CDNConfig, prepared *PreparedUpload) (UploadedFile, error) {
	if prepared == nil || len(prepared.Encrypted) == 0 ||
		len(prepared.Encrypted) >= MaxTransferBytes ||
		prepared.PlaintextBytes == 0 ||
		len(prepared.AESKey) != 16 || len(prepared.FileKey) != 32 {
		return UploadedFile{}, errors.New("invalid prepared upload")
	}
	if _, err := EncryptRecipient(prepared.Destination); err != nil {
		return UploadedFile{}, err
	}
	if err := validUploadName(prepared.FileName); err != nil {
		return UploadedFile{}, err
	}
	total := len(prepared.Encrypted)
	fileID := ""
	for sequence := uint32(1); ; sequence++ {
		if err := ctx.Err(); err != nil {
			return UploadedFile{}, err
		}
		start := (int(sequence) - 1) * uploadChunkBytes
		if start >= total {
			break
		}
		end := start + uploadChunkBytes
		if end > total {
			end = total
		}
		chunk := prepared.Encrypted[start:end]
		fields, err := uploadFields(config, prepared, sequence, start, end-1, chunk)
		if err != nil {
			return UploadedFile{}, err
		}
		reply, err := p.Post(ctx, "/uploadv3", fields)
		if err != nil {
			return UploadedFile{}, err
		}
		if err := validateUploadReply(reply, sequence, start, end-1, &fileID); err != nil {
			return UploadedFile{}, err
		}
	}
	if fileID == "" {
		return UploadedFile{}, errors.New("CDN upload returned no file identifier")
	}
	return UploadedFile{FileID: fileID, MD5: prepared.MD5, SHA256: prepared.SHA256}, nil
}

func uploadFields(config wire.CDNConfig, prepared *PreparedUpload, sequence uint32, start, end int, chunk []byte) (CdnFields, error) {
	if sequence == 0 || len(chunk) == 0 || len(chunk) > uploadChunkBytes || start < 0 || end < start {
		return nil, errors.New("invalid upload range")
	}
	recipient, err := EncryptRecipient(prepared.Destination)
	if err != nil {
		return nil, err
	}
	chunkDigest := md5.Sum(chunk)
	fields := CdnFields{}
	for key, value := range map[string]string{
		"ver":            strconv.FormatUint(uint64(config.Version), 10),
		"weixinnum":      strconv.FormatUint(uint64(config.UIN), 10),
		"seq":            strconv.FormatUint(uint64(sequence), 10),
		"clientversion":  strconv.FormatUint(uint64(config.ClientVersion), 10),
		"nettype":        "1",
		"acceptdupack":   "1",
		"safeproto":      "1",
		"filetype":       strconv.FormatUint(uint64(prepared.Kind), 10),
		"wxchattype":     "0",
		"lastretcode":    "0",
		"ipseq":          "0",
		"largesvideo":    "0",
		"sourceflag":     "0",
		"hasthumb":       "0",
		"compresstype":   "0",
		"nocheckaeskey":  "1",
		"enablehit":      "0",
		"existancecheck": "0",
		"apptype":        "0",
		"totalsize":      strconv.Itoa(len(prepared.Encrypted)),
		"rawtotalsize":   strconv.FormatUint(uint64(prepared.PlaintextBytes), 10),
		"thumbtotalsize": "0",
		"rawthumbsize":   "0",
		"encthumbcrc":    "0",
		"advideoflag":    "0",
		"rangestart":     strconv.Itoa(start),
		"rangeend":       strconv.Itoa(end),
		"touser":         recipient,
		"filekey":        prepared.FileKey,
		"localname":      escapedComponent(prepared.FileName),
		"filedatamd5":    hex.EncodeToString(chunkDigest[:]),
		"filemd5":        prepared.MD5,
		"rawfilemd5":     prepared.MD5,
		"blockmd5":       hex.EncodeToString(chunkDigest[:]),
	} {
		fields[key] = []byte(value)
	}
	fields["clientostype"] = []byte(config.ClientOSType)
	fields["authkey"] = append([]byte(nil), config.AuthKey...)
	fields["rawthumbmd5"] = []byte{}
	fields["filedata"] = append([]byte(nil), chunk...)
	return fields, nil
}

func validateUploadReply(reply CdnFields, sequence uint32, start, end int, fileID *string) error {
	retcode, err := cdnInteger(reply, "retcode")
	if err != nil {
		return err
	}
	if retcode != 0 {
		return &ServiceRejected{Code: retcode}
	}
	for key, expected := range map[string]int64{
		"seq":        int64(sequence),
		"rangestart": int64(start),
		"rangeend":   int64(end),
	} {
		if _, present := reply[key]; !present {
			continue
		}
		value, err := cdnInteger(reply, key)
		if err != nil || value != expected {
			return errors.New("CDN upload correlation mismatch")
		}
	}
	if raw, present := reply["fileid"]; present {
		value := string(raw)
		if value == "" || len(value) > 4096 || !validFileID(value) {
			return errors.New("invalid uploaded file identifier")
		}
		if *fileID != "" && *fileID != value {
			return errors.New("CDN upload file identifier changed")
		}
		*fileID = value
	}
	return nil
}

func cdnInteger(fields CdnFields, key string) (int64, error) {
	raw, ok := fields[key]
	if !ok || len(raw) == 0 || len(raw) > 16 {
		return 0, errors.New("missing CDN integer")
	}
	text := string(raw)
	for i, b := range []byte(text) {
		if (b >= '0' && b <= '9') || (i == 0 && b == '-') {
			continue
		}
		return 0, errors.New("invalid CDN integer")
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, errors.New("invalid CDN integer")
	}
	return value, nil
}

func validFileID(value string) bool {
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || strings.ContainsRune("-_@.+/=", rune(b)) {
			continue
		}
		return false
	}
	return true
}

func escapedComponent(value string) string {
	var builder strings.Builder
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || strings.ContainsRune("-_.!~*'()", rune(b)) {
			builder.WriteByte(b)
			continue
		}
		fmt.Fprintf(&builder, "%%%02X", b)
	}
	return builder.String()
}

// Upload submits one prepared file through the client's CDN carrier.
func (c *CDNClient) Upload(ctx context.Context, prepared *PreparedUpload) (UploadedFile, error) {
	return Upload(ctx, c, c.config, prepared)
}
