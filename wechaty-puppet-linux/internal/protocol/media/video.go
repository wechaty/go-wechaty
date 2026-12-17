package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"strconv"
	"strings"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

// InspectVideoContainer validates top-level ISO BMFF / QuickTime boxes (ftyp,
// moov, mdat) verbatim from upstream wechat-media/src/video.rs.
func InspectVideoContainer(input []byte) (string, error) {
	length := uint64(len(input))
	var (
		offset      uint64
		boxes       int
		hasMoov     bool
		hasMdat     bool
		hasFtyp     bool
		contentType = "video/quicktime"
	)
	for offset < length {
		boxes++
		if boxes > 65_536 {
			return "", errors.New("invalid_video_source")
		}
		remaining := length - offset
		if remaining < 8 {
			return "", errors.New("invalid_video_source")
		}
		size32 := binary.BigEndian.Uint32(input[offset : offset+4])
		kind := string(input[offset+4 : offset+8])
		var size, header uint64
		switch size32 {
		case 0:
			size, header = remaining, 8
		case 1:
			if remaining < 16 {
				return "", errors.New("invalid_video_source")
			}
			size = binary.BigEndian.Uint64(input[offset+8 : offset+16])
			header = 16
		default:
			size, header = uint64(size32), 8
		}
		if size < header || size > remaining {
			return "", errors.New("invalid_video_source")
		}
		switch kind {
		case "ftyp":
			if hasFtyp || size < header+8 || (size-header)%4 != 0 {
				return "", errors.New("invalid_video_source")
			}
			hasFtyp = true
			brand := string(input[offset+header : offset+header+4])
			switch {
			case brand == "qt  ":
				contentType = "video/quicktime"
			case strings.HasPrefix(brand, "3g2"):
				contentType = "video/3gpp2"
			case strings.HasPrefix(brand, "3g"):
				contentType = "video/3gpp"
			case brand == "mjp2" || brand == "mj2s":
				contentType = "video/mj2"
			default:
				contentType = "video/mp4"
			}
		case "moov":
			hasMoov = size > header
		case "mdat":
			if size > header {
				hasMdat = true
			}
		}
		offset += size
	}
	if !hasMoov || !hasMdat {
		return "", errors.New("invalid_video_source")
	}
	return contentType, nil
}

// extractMP4DurationSeconds scans moov/mvhd for duration in whole seconds.
// Returns 0 when absent or unreadable.
func extractMP4DurationSeconds(input []byte) uint32 {
	length := uint64(len(input))
	var offset uint64
	for offset+8 <= length {
		size, header, kind, ok := readBoxHeader(input, offset, length)
		if !ok {
			return 0
		}
		if kind == "moov" {
			return scanMoovForMVHD(input[offset+header : offset+size])
		}
		offset += size
	}
	return 0
}

func scanMoovForMVHD(moov []byte) uint32 {
	length := uint64(len(moov))
	var offset uint64
	for offset+8 <= length {
		size, header, kind, ok := readBoxHeader(moov, offset, length)
		if !ok {
			return 0
		}
		if kind == "mvhd" {
			payload := moov[offset+header : offset+size]
			if len(payload) < 20 {
				return 0
			}
			version := payload[0]
			var timescale uint32
			var duration uint64
			switch version {
			case 0:
				if len(payload) < 20 {
					return 0
				}
				timescale = binary.BigEndian.Uint32(payload[12:16])
				duration = uint64(binary.BigEndian.Uint32(payload[16:20]))
			case 1:
				if len(payload) < 32 {
					return 0
				}
				timescale = binary.BigEndian.Uint32(payload[20:24])
				duration = binary.BigEndian.Uint64(payload[24:32])
			default:
				return 0
			}
			if timescale == 0 || duration == 0 {
				return 0
			}
			sec := (duration + uint64(timescale)/2) / uint64(timescale)
			if sec == 0 {
				sec = 1
			}
			if sec > 86400 {
				sec = 86400
			}
			return uint32(sec)
		}
		offset += size
	}
	return 0
}

func readBoxHeader(buf []byte, offset, limit uint64) (size, header uint64, kind string, ok bool) {
	remaining := limit - offset
	if remaining < 8 {
		return 0, 0, "", false
	}
	size32 := binary.BigEndian.Uint32(buf[offset : offset+4])
	kind = string(buf[offset+4 : offset+8])
	switch size32 {
	case 0:
		size, header = remaining, 8
	case 1:
		if remaining < 16 {
			return 0, 0, "", false
		}
		size = binary.BigEndian.Uint64(buf[offset+8 : offset+16])
		header = 16
	default:
		size, header = uint64(size32), 8
	}
	if size < header || size > remaining {
		return 0, 0, "", false
	}
	return size, header, kind, true
}

func defaultVideoThumbnailJPEG() ([]byte, uint32, uint32, error) {
	const w, h = 160, 120
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{R: 24, G: 28, B: 36, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, bg)
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 75}); err != nil {
		return nil, 0, 0, err
	}
	return out.Bytes(), w, h, nil
}

// PreparedVideo holds encrypted video + JPEG thumbnail pairs ready for CDN upload.
type PreparedVideo struct {
	Video       *PreparedUpload
	Thumbnail   *PreparedUpload
	ThumbWidth  uint32
	ThumbHeight uint32
	PlaySeconds uint32
	MIMEType    string
}

// UploadedVideo holds correlated CDN file IDs for video + thumbnail.
type UploadedVideo struct {
	Video     UploadedFile
	Thumbnail UploadedFile
}

// NewPreparedVideo validates an MP4/MOV video container and encrypts the video
// plus a JPEG thumbnail (using customThumb if provided, else a compact fallback
// poster JPEG) for CDN upload and CGI 149 uploadvideo.
func NewPreparedVideo(raw []byte, fileName, destination string, customThumb []byte, playSeconds uint32) (*PreparedVideo, error) {
	if len(raw) == 0 || len(raw) > MaxNativeUploadBytes {
		return nil, errors.New("invalid video size")
	}
	mimeType, err := InspectVideoContainer(raw)
	if err != nil {
		return nil, err
	}
	if playSeconds == 0 {
		playSeconds = extractMP4DurationSeconds(raw)
	}
	if playSeconds == 0 {
		playSeconds = 1
	}

	var thumbBytes []byte
	var tw, th uint32
	if len(customThumb) > 0 {
		cfg, _, err := decodeImageConfig(customThumb)
		if err != nil {
			return nil, err
		}
		decoded, _, err := image.Decode(bytes.NewReader(customThumb))
		if err != nil {
			return nil, errors.New("invalid video thumbnail")
		}
		fitted, w, h, err := fitJPEG(decoded, imageThumbEdge, maxImageVariant)
		if err != nil {
			return nil, err
		}
		_ = cfg
		thumbBytes, tw, th = fitted, uint32(w), uint32(h)
	} else {
		thumbBytes, tw, th, err = defaultVideoThumbnailJPEG()
		if err != nil {
			return nil, err
		}
	}

	videoKey := make([]byte, 16)
	videoFileKey := make([]byte, 16)
	thumbKey := make([]byte, 16)
	thumbFileKey := make([]byte, 16)
	for _, buf := range [][]byte{videoKey, videoFileKey, thumbKey, thumbFileKey} {
		if _, err := rand.Read(buf); err != nil {
			return nil, err
		}
	}
	prepVideo, err := PrepareUpload(raw, MediaVideo, fileName, destination, videoKey, hex.EncodeToString(videoFileKey))
	if err != nil {
		return nil, err
	}
	prepThumb, err := PrepareUpload(thumbBytes, MediaThumbnail, "thumb.jpg", destination, thumbKey, hex.EncodeToString(thumbFileKey))
	if err != nil {
		return nil, err
	}
	return &PreparedVideo{
		Video:       prepVideo,
		Thumbnail:   prepThumb,
		ThumbWidth:  tw,
		ThumbHeight: th,
		PlaySeconds: playSeconds,
		MIMEType:    mimeType,
	}, nil
}

// UploadVideo uploads both the video and its thumbnail over CDN.
func UploadVideo(ctx context.Context, p Poster, config wire.CDNConfig, prepared *PreparedVideo) (UploadedVideo, error) {
	if prepared == nil || prepared.Video == nil || prepared.Thumbnail == nil {
		return UploadedVideo{}, errors.New("invalid prepared video")
	}
	vid, err := Upload(ctx, p, config, prepared.Video)
	if err != nil {
		return UploadedVideo{}, err
	}
	thumb, err := Upload(ctx, p, config, prepared.Thumbnail)
	if err != nil {
		return UploadedVideo{}, err
	}
	return UploadedVideo{Video: vid, Thumbnail: thumb}, nil
}

// UploadVideo submits one prepared video + thumbnail through c.
func (c *CDNClient) UploadVideo(ctx context.Context, prepared *PreparedVideo) (UploadedVideo, error) {
	return UploadVideo(ctx, c, c.config, prepared)
}

// VideoXML renders local metadata XML for an accepted video upload matching
// upstream media_send.rs:local_video_xml.
func VideoXML(prepared *PreparedVideo, uploaded UploadedVideo) (string, error) {
	if prepared == nil || prepared.Video == nil || prepared.Thumbnail == nil ||
		prepared.PlaySeconds == 0 || uploaded.Video.FileID == "" || uploaded.Thumbnail.FileID == "" {
		return "", errors.New("invalid video metadata")
	}
	var b strings.Builder
	b.WriteString(`<msg><videomsg`)
	writeAttr(&b, "aeskey", hex.EncodeToString(prepared.Video.AESKey))
	writeAttr(&b, "cdnvideourl", uploaded.Video.FileID)
	writeAttr(&b, "length", strconv.FormatUint(uint64(prepared.Video.PlaintextBytes), 10))
	writeAttr(&b, "md5", strings.ToLower(prepared.Video.MD5))
	writeAttr(&b, "playlength", strconv.FormatUint(uint64(prepared.PlaySeconds), 10))
	writeAttr(&b, "cdnthumburl", uploaded.Thumbnail.FileID)
	writeAttr(&b, "cdnthumbaeskey", hex.EncodeToString(prepared.Thumbnail.AESKey))
	writeAttr(&b, "cdnthumblength", strconv.FormatUint(uint64(prepared.Thumbnail.PlaintextBytes), 10))
	writeAttr(&b, "cdnthumbwidth", strconv.FormatUint(uint64(prepared.ThumbWidth), 10))
	writeAttr(&b, "cdnthumbheight", strconv.FormatUint(uint64(prepared.ThumbHeight), 10))
	b.WriteString(` /></msg>`)
	return b.String(), nil
}

func writeAttr(b *strings.Builder, key, val string) {
	b.WriteByte(' ')
	b.WriteString(key)
	b.WriteString(`="`)
	b.WriteString(fileXMLReplacer.Replace(val))
	b.WriteByte('"')
}
