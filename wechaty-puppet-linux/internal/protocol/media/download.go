package media

import (
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const (
	downloadChunkOrdinary = 65536
	downloadChunkLarge    = 512 * 1024
)

// DownloadDescriptor describes one native CDN object to fetch and decrypt.
// AESKey is secret account material.
type DownloadDescriptor struct {
	FileID        string
	AESKey        []byte
	Kind          MediaKind
	ExpectedBytes *uint64
	ExpectedMD5   string
	StrictSize    bool
	// Voice downloads over /download with filetype=15 (upstream VoiceCdnDescriptor).
	Voice bool
}

// DownloadedMedia is one verified, decrypted CDN media object.
type DownloadedMedia struct {
	Bytes               []byte
	MD5                 string
	SHA256              string
	SubstitutedFileType *uint32
	PictureFormat       *uint32
}

// Download fetches and decrypts one bounded CDN object through p.
func Download(ctx context.Context, p Poster, config wire.CDNConfig, desc DownloadDescriptor) (DownloadedMedia, error) {
	if err := validateDownloadDescriptor(desc); err != nil {
		return DownloadedMedia{}, err
	}
	large := !desc.Voice && desc.Kind == MediaLargeFile
	largeVideo := !desc.Voice && desc.Kind == MediaVideo &&
		desc.ExpectedBytes != nil && *desc.ExpectedBytes > MaxTransferBytes
	strictTransfer := large || largeVideo

	plaintextLimit := MaxTransferBytes
	switch {
	case desc.Voice:
		plaintextLimit = MaxVoiceCDNBytes
	case large:
		plaintextLimit = MaxLargeFileBytes
	case largeVideo:
		plaintextLimit = MaxLargeFileBytes
	}
	chunkBytes := downloadChunkOrdinary
	if strictTransfer {
		chunkBytes = downloadChunkLarge
	}
	ciphertextLimit := (plaintextLimit/aes.BlockSize + 1) * aes.BlockSize
	var expectedCiphertext int
	if strictTransfer {
		if desc.ExpectedBytes == nil || *desc.ExpectedBytes == 0 || *desc.ExpectedBytes > uint64(plaintextLimit) {
			return DownloadedMedia{}, errors.New("invalid large file size")
		}
		expectedCiphertext = (int(*desc.ExpectedBytes)/aes.BlockSize + 1) * aes.BlockSize
	} else if desc.ExpectedBytes != nil && *desc.ExpectedBytes > uint64(plaintextLimit) {
		return DownloadedMedia{}, errors.New("advertised media size outside limit")
	}

	path := "/download"
	if large {
		path = "/downloadbig"
	}
	filetype := uint64(desc.Kind)
	if desc.Voice {
		filetype = 15
	}

	var (
		cipherBuf           []byte
		position            int
		total               int
		substitutedFileType *uint32
		pictureFormat       *uint32
		serverMD5           string
	)
	maxSeq := uint32((ciphertextLimit + chunkBytes - 1) / chunkBytes)
	for seq := uint32(1); seq <= maxSeq; seq++ {
		if err := ctx.Err(); err != nil {
			return DownloadedMedia{}, err
		}
		reqEnd := chunkBytes - 1
		if total > 0 {
			reqEnd = position + chunkBytes - 1
			if reqEnd >= total {
				reqEnd = total - 1
			}
		}
		fields := downloadFields(config, seq, filetype, desc.FileID, position, reqEnd)
		reply, err := p.Post(ctx, path, fields)
		if err != nil {
			return DownloadedMedia{}, err
		}
		retcode, err := cdnInteger(reply, "retcode")
		if err != nil {
			return DownloadedMedia{}, err
		}
		if retcode != 0 {
			return DownloadedMedia{}, &ServiceRejected{Code: retcode}
		}
		if strictTransfer || reply["seq"] != nil {
			actualSeq, err := cdnInteger(reply, "seq")
			if err != nil || actualSeq != int64(seq) {
				return DownloadedMedia{}, errors.New("CDN download sequence mismatch")
			}
		}
		totalVal, err := cdnInteger(reply, "totalsize")
		if err != nil || totalVal <= 0 || totalVal > int64(ciphertextLimit) || totalVal%aes.BlockSize != 0 {
			return DownloadedMedia{}, errors.New("invalid CDN download total size")
		}
		size := int(totalVal)
		if expectedCiphertext > 0 && size != expectedCiphertext {
			return DownloadedMedia{}, errors.New("CDN download total size mismatch")
		}
		if total == 0 {
			total = size
			cipherBuf = make([]byte, 0, total)
		} else if total != size {
			return DownloadedMedia{}, errors.New("CDN download total size changed")
		}
		rangeStart, err := cdnInteger(reply, "rangestart")
		if err != nil || int(rangeStart) != position {
			return DownloadedMedia{}, errors.New("CDN download rangestart mismatch")
		}
		rangeEnd, err := cdnInteger(reply, "rangeend")
		if err != nil || int(rangeEnd) < position || int(rangeEnd) >= total {
			return DownloadedMedia{}, errors.New("CDN download rangeend invalid")
		}
		data := reply["filedata"]
		if len(data) == 0 || position+len(data)-1 != int(rangeEnd) || position+len(data) > total {
			return DownloadedMedia{}, errors.New("CDN download range length mismatch")
		}
		if rawSub, ok := reply["substituteftype"]; ok && len(rawSub) > 0 {
			if v, err := cdnInteger(reply, "substituteftype"); err == nil && v >= 0 {
				u := uint32(v)
				substitutedFileType = &u
			}
		}
		if rawFmt, ok := reply["rsppicformat"]; ok && len(rawFmt) > 0 {
			if v, err := cdnInteger(reply, "rsppicformat"); err == nil && v >= 0 {
				u := uint32(v)
				pictureFormat = &u
			}
		}
		if rawMD5, ok := reply["rawfilemd5"]; ok && len(rawMD5) == 32 && hex32(string(rawMD5)) {
			val := strings.ToLower(string(rawMD5))
			if serverMD5 != "" && serverMD5 != val {
				return DownloadedMedia{}, errors.New("CDN source checksum changed")
			}
			serverMD5 = val
		}
		cipherBuf = append(cipherBuf, data...)
		position += len(data)
		if position == total {
			break
		}
	}
	if total == 0 || position != total {
		return DownloadedMedia{}, errors.New("CDN download incomplete")
	}
	plain, err := DecryptECB(cipherBuf, desc.AESKey)
	if err != nil {
		return DownloadedMedia{}, err
	}
	if len(plain) > plaintextLimit {
		return DownloadedMedia{}, errors.New("CDN plaintext exceeds limit")
	}
	sumMD5 := md5.Sum(plain)
	digest := hex.EncodeToString(sumMD5[:])
	sumSHA := sha256.Sum256(plain)

	// Allow CDN-transcoded original JPEG responses when non-strict, matching upstream media.rs.
	transcodedOriginalJPEG := desc.Kind == MediaOriginal && !desc.StrictSize &&
		pictureFormat != nil && *pictureFormat == 1 &&
		substitutedFileType != nil && *substitutedFileType == 1 &&
		len(plain) >= 3 && plain[0] == 0xff && plain[1] == 0xd8 && plain[2] == 0xff

	if desc.ExpectedBytes != nil && *desc.ExpectedBytes != uint64(len(plain)) {
		if strictTransfer || desc.StrictSize || (desc.Kind == MediaOriginal && !transcodedOriginalJPEG) {
			return DownloadedMedia{}, errors.New("advertised media size mismatch")
		}
	}
	if desc.ExpectedMD5 != "" && hex32(desc.ExpectedMD5) && !transcodedOriginalJPEG {
		if !strings.EqualFold(digest, desc.ExpectedMD5) {
			return DownloadedMedia{}, errors.New("advertised media checksum mismatch")
		}
	}
	if serverMD5 != "" && !transcodedOriginalJPEG && !strings.EqualFold(digest, serverMD5) {
		return DownloadedMedia{}, errors.New("CDN source checksum mismatch")
	}

	return DownloadedMedia{
		Bytes:               plain,
		MD5:                 digest,
		SHA256:              hex.EncodeToString(sumSHA[:]),
		SubstitutedFileType: substitutedFileType,
		PictureFormat:       pictureFormat,
	}, nil
}

// Download fetches and decrypts one bounded CDN object through c.
func (c *CDNClient) Download(ctx context.Context, desc DownloadDescriptor) (DownloadedMedia, error) {
	return Download(ctx, c, c.config, desc)
}

func validateDownloadDescriptor(desc DownloadDescriptor) error {
	if desc.FileID == "" || len(desc.FileID) > 8192 || !utf8.ValidString(desc.FileID) || len(desc.AESKey) != 16 {
		return errors.New("invalid download descriptor")
	}
	for _, r := range desc.FileID {
		if unicode.IsControl(r) {
			return errors.New("invalid download descriptor")
		}
	}
	return nil
}

func downloadFields(config wire.CDNConfig, seq uint32, filetype uint64, fileID string, start, end int) CdnFields {
	fields := CdnFields{
		"ver":           []byte(strconv.FormatUint(uint64(config.Version), 10)),
		"weixinnum":     []byte(strconv.FormatUint(uint64(config.UIN), 10)),
		"seq":           []byte(strconv.FormatUint(uint64(seq), 10)),
		"clientversion": []byte(strconv.FormatUint(uint64(config.ClientVersion), 10)),
		"nettype":       []byte("1"),
		"acceptdupack":  []byte("1"),
		"safeproto":     []byte("1"),
		"filetype":      []byte(strconv.FormatUint(filetype, 10)),
		"wxchattype":    []byte("0"),
		"lastretcode":   []byte("0"),
		"ipseq":         []byte("0"),
		"largesvideo":   []byte("0"),
		"sourceflag":    []byte("0"),
		"wxautostart":   []byte("0"),
		"downpicformat": []byte("1"),
		"rangestart":    []byte(strconv.Itoa(start)),
		"rangeend":      []byte(strconv.Itoa(end)),
		"wxmsgflag":     []byte{},
		"fileid":        []byte(fileID),
		"clientostype":  []byte(config.ClientOSType),
		"authkey":       append([]byte(nil), config.AuthKey...),
	}
	return fields
}

// ImageXMLMeta holds CDN download descriptors parsed from a type-3 <msg><img .../></msg>.
type ImageXMLMeta struct {
	AESKey      []byte
	ThumbAESKey []byte
	BigFileID   string
	MidFileID   string
	ThumbFileID string
	HDLength    uint64
	Length      uint64
	ThumbLength uint64
	MD5         string
}

// ParseImageMessageXML extracts CDN image descriptors from a type-3 XML payload.
func ParseImageMessageXML(xmlText string) (ImageXMLMeta, error) {
	body := stripXMLPrefix(xmlText)
	var envelope struct {
		Img struct {
			AESKey      string `xml:"aeskey,attr"`
			ThumbAESKey string `xml:"cdnthumbaeskey,attr"`
			BigURL      string `xml:"cdnbigimgurl,attr"`
			MidURL      string `xml:"cdnmidimgurl,attr"`
			ThumbURL    string `xml:"cdnthumburl,attr"`
			HDLength    string `xml:"hdlength,attr"`
			Length      string `xml:"length,attr"`
			ThumbLength string `xml:"cdnthumblength,attr"`
			MD5         string `xml:"md5,attr"`
		} `xml:"img"`
	}
	if err := xml.Unmarshal([]byte(body), &envelope); err != nil {
		return ImageXMLMeta{}, errors.New("invalid image XML")
	}
	key, err := decodeHexAESKey(envelope.Img.AESKey)
	if err != nil {
		return ImageXMLMeta{}, err
	}
	thumbKey := key
	if envelope.Img.ThumbAESKey != "" {
		if parsed, err := decodeHexAESKey(envelope.Img.ThumbAESKey); err == nil {
			thumbKey = parsed
		}
	}
	meta := ImageXMLMeta{
		AESKey:      key,
		ThumbAESKey: thumbKey,
		BigFileID:   strings.TrimSpace(envelope.Img.BigURL),
		MidFileID:   strings.TrimSpace(envelope.Img.MidURL),
		ThumbFileID: strings.TrimSpace(envelope.Img.ThumbURL),
		HDLength:    parseOptionalUint64(envelope.Img.HDLength),
		Length:      parseOptionalUint64(envelope.Img.Length),
		ThumbLength: parseOptionalUint64(envelope.Img.ThumbLength),
		MD5:         strings.TrimSpace(envelope.Img.MD5),
	}
	if meta.BigFileID == "" && meta.MidFileID == "" && meta.ThumbFileID == "" {
		return ImageXMLMeta{}, errors.New("image XML has no CDN file identifier")
	}
	return meta, nil
}

// FileXMLMeta holds CDN download metadata parsed from a type-49 subtype-6 file XML.
type FileXMLMeta struct {
	Title    string
	FileExt  string
	TotalLen uint64
	FileID   string
	AESKey   []byte
	MD5      string
}

// ParseFileMessageXML extracts CDN attachment metadata from a type-49 subtype-6 XML payload.
func ParseFileMessageXML(xmlText string) (FileXMLMeta, error) {
	body := stripXMLPrefix(xmlText)
	var envelope struct {
		AppMsg struct {
			Title     string `xml:"title"`
			Type      string `xml:"type"`
			MD5       string `xml:"md5"`
			AppAttach struct {
				TotalLen     string `xml:"totallen"`
				FileExt      string `xml:"fileext"`
				CDNAttachURL string `xml:"cdnattachurl"`
				AESKey       string `xml:"aeskey"`
			} `xml:"appattach"`
		} `xml:"appmsg"`
	}
	if err := xml.Unmarshal([]byte(body), &envelope); err != nil {
		return FileXMLMeta{}, errors.New("invalid file XML")
	}
	if strings.TrimSpace(envelope.AppMsg.Type) != "6" {
		return FileXMLMeta{}, errors.New("not a file attachment app message")
	}
	key, err := decodeHexAESKey(envelope.AppMsg.AppAttach.AESKey)
	if err != nil {
		return FileXMLMeta{}, err
	}
	fileID := strings.TrimSpace(envelope.AppMsg.AppAttach.CDNAttachURL)
	if fileID == "" {
		return FileXMLMeta{}, errors.New("file XML has no CDN attachment URL")
	}
	return FileXMLMeta{
		Title:    strings.TrimSpace(envelope.AppMsg.Title),
		FileExt:  strings.TrimSpace(envelope.AppMsg.AppAttach.FileExt),
		TotalLen: parseOptionalUint64(envelope.AppMsg.AppAttach.TotalLen),
		FileID:   fileID,
		AESKey:   key,
		MD5:      strings.TrimSpace(envelope.AppMsg.MD5),
	}, nil
}

// VideoXMLMeta holds CDN download metadata parsed from a type-43 <msg><videomsg .../></msg>.
type VideoXMLMeta struct {
	FileID      string
	AESKey      []byte
	Length      uint64
	MD5         string
	RawFileID   string
	RawAESKey   []byte
	RawLength   uint64
	RawMD5      string
	PlayLength  uint32
	ThumbFileID string
	ThumbAESKey []byte
	ThumbLength uint64
}

// ParseVideoMessageXML extracts CDN video metadata from a type-43 XML payload.
func ParseVideoMessageXML(xmlText string) (VideoXMLMeta, error) {
	body := stripXMLPrefix(xmlText)
	var envelope struct {
		Video struct {
			AESKey      string `xml:"aeskey,attr"`
			VideoURL    string `xml:"cdnvideourl,attr"`
			Length      string `xml:"length,attr"`
			MD5         string `xml:"md5,attr"`
			RawURL      string `xml:"cdnrawvideourl,attr"`
			RawAESKey   string `xml:"cdnrawvideoaeskey,attr"`
			RawLength   string `xml:"rawlength,attr"`
			RawMD5      string `xml:"rawmd5,attr"`
			PlayLength  string `xml:"playlength,attr"`
			ThumbURL    string `xml:"cdnthumburl,attr"`
			ThumbAESKey string `xml:"cdnthumbaeskey,attr"`
			ThumbLength string `xml:"cdnthumblength,attr"`
		} `xml:"videomsg"`
	}
	if err := xml.Unmarshal([]byte(body), &envelope); err != nil {
		return VideoXMLMeta{}, errors.New("invalid video XML")
	}
	key, err := decodeHexAESKey(envelope.Video.AESKey)
	if err != nil {
		return VideoXMLMeta{}, err
	}
	fileID := strings.TrimSpace(envelope.Video.VideoURL)
	if fileID == "" {
		return VideoXMLMeta{}, errors.New("video XML has no CDN file identifier")
	}
	meta := VideoXMLMeta{
		FileID:      fileID,
		AESKey:      key,
		Length:      parseOptionalUint64(envelope.Video.Length),
		MD5:         strings.TrimSpace(envelope.Video.MD5),
		RawFileID:   strings.TrimSpace(envelope.Video.RawURL),
		RawLength:   parseOptionalUint64(envelope.Video.RawLength),
		RawMD5:      strings.TrimSpace(envelope.Video.RawMD5),
		PlayLength:  uint32(parseOptionalUint64(envelope.Video.PlayLength)),
		ThumbFileID: strings.TrimSpace(envelope.Video.ThumbURL),
		ThumbLength: parseOptionalUint64(envelope.Video.ThumbLength),
	}
	if envelope.Video.RawAESKey != "" {
		if k, err := decodeHexAESKey(envelope.Video.RawAESKey); err == nil {
			meta.RawAESKey = k
		}
	}
	if envelope.Video.ThumbAESKey != "" {
		if k, err := decodeHexAESKey(envelope.Video.ThumbAESKey); err == nil {
			meta.ThumbAESKey = k
		}
	}
	return meta, nil
}

// VoiceXMLMeta holds voice download metadata parsed from a type-34 <msg><voicemsg .../></msg>.
type VoiceXMLMeta struct {
	VoiceURL    string
	AESKey      []byte
	Length      uint32
	VoiceLength uint32
	VoiceFormat uint32
}

// ParseVoiceMessageXML extracts voice metadata from a type-34 XML payload.
func ParseVoiceMessageXML(xmlText string) (VoiceXMLMeta, error) {
	body := stripXMLPrefix(xmlText)
	var envelope struct {
		Voice struct {
			VoiceURL    string `xml:"voiceurl,attr"`
			AESKey      string `xml:"aeskey,attr"`
			Length      string `xml:"length,attr"`
			VoiceLength string `xml:"voicelength,attr"`
			VoiceFormat string `xml:"voiceformat,attr"`
		} `xml:"voicemsg"`
	}
	if err := xml.Unmarshal([]byte(body), &envelope); err != nil {
		return VoiceXMLMeta{}, errors.New("invalid voice XML")
	}
	meta := VoiceXMLMeta{
		VoiceURL:    strings.TrimSpace(envelope.Voice.VoiceURL),
		Length:      uint32(parseOptionalUint64(envelope.Voice.Length)),
		VoiceLength: uint32(parseOptionalUint64(envelope.Voice.VoiceLength)),
		VoiceFormat: uint32(parseOptionalUint64(envelope.Voice.VoiceFormat)),
	}
	if envelope.Voice.AESKey != "" {
		if k, err := decodeHexAESKey(envelope.Voice.AESKey); err == nil {
			meta.AESKey = k
		}
	}
	return meta, nil
}

func stripXMLPrefix(raw string) string {
	idx := strings.IndexByte(raw, '<')
	if idx < 0 {
		return raw
	}
	return raw[idx:]
}

func decodeHexAESKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if len(s) != 32 {
		return nil, errors.New("invalid hex AES key")
	}
	key, err := hex.DecodeString(s)
	if err != nil || len(key) != 16 {
		return nil, errors.New("invalid hex AES key")
	}
	return key, nil
}

func parseOptionalUint64(raw string) uint64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return v
}
