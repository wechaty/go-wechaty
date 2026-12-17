package media

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	_ "golang.org/x/image/webp"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const (
	maxImageEdge      = 32768
	maxGIFEdge        = 8192
	maxWebPEdge       = 4096
	maxWebPPixels     = 4_000_000
	maxImagePixels    = 16_777_216
	maxImageVariant   = 65520
	maxVariantEdge    = 4096
	imagePrimaryEdge  = 1280
	imageStandardEdge = 640
	imageThumbEdge    = 160
)

var imageJPEGQualities = [...]int{85, 70, 55, 40}

// ImageVariant is one encrypted JPEG preview copy. The encrypted bytes share
// the upload's AES key and are embedded in the primary CDN object.
type ImageVariant struct {
	Encrypted         []byte
	PlaintextBytes    uint32
	Width             uint32
	Height            uint32
	MD5               string
	SHA256            string
	Checksum          uint32
	EncryptedChecksum uint32
}

// PreparedImage is one image upload: a primary JPEG plus embedded standard and
// thumbnail copies encrypted with the same key.
type PreparedImage struct {
	Primary   *PreparedUpload
	Standard  ImageVariant
	Thumbnail ImageVariant
	Width     uint32
	Height    uint32
}

// UploadedImage is one correlated image upload result. All copies reference the
// same CDN file identifier.
type UploadedImage struct {
	FileID          string
	StandardMD5     string
	StandardBytes   uint32
	ThumbnailBytes  uint32
	ThumbnailWidth  uint32
	ThumbnailHeight uint32
}

// NewPreparedImage decodes one bounded JPEG, PNG, GIF or static WebP source,
// normalizes JPEG EXIF orientation, renders JPEG primary/standard/thumbnail
// copies and encrypts them with fresh material. Animated GIFs are reduced to
// their first frame.
func NewPreparedImage(raw []byte, fileName, destination string) (*PreparedImage, error) {
	config, format, err := decodeImageConfig(raw)
	if err != nil {
		return nil, err
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("invalid image data")
	}
	oriented := false
	if format == "jpeg" {
		if orient := jpegExifOrientation(raw); orient >= 2 && orient <= 8 {
			decoded = applyExifOrientation(decoded, orient)
			b := decoded.Bounds()
			config.Width, config.Height = b.Dx(), b.Dy()
			oriented = true
		}
	}
	primary, width, height, err := imagePrimary(raw, format, oriented, config.Width, config.Height, decoded)
	if err != nil {
		return nil, err
	}
	primaryImage, _, err := image.Decode(bytes.NewReader(primary))
	if err != nil {
		return nil, errors.New("invalid primary image")
	}
	standard, standardWidth, standardHeight, err := fitJPEG(primaryImage, imageStandardEdge, maxImageVariant)
	if err != nil {
		return nil, err
	}
	standardImage, _, err := image.Decode(bytes.NewReader(standard))
	if err != nil {
		return nil, errors.New("invalid standard image")
	}
	thumbnail, thumbWidth, thumbHeight, err := fitJPEG(standardImage, imageThumbEdge, maxImageVariant)
	if err != nil {
		return nil, err
	}
	if err := validateVariantDimensions(width, height, standardWidth, standardHeight, thumbWidth, thumbHeight); err != nil {
		return nil, err
	}
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	fileKey := make([]byte, 16)
	if _, err := rand.Read(fileKey); err != nil {
		return nil, err
	}
	preparedPrimary, err := PrepareUpload(primary, MediaOriginal, fileName, destination, key, hex.EncodeToString(fileKey))
	if err != nil {
		return nil, err
	}
	preparedStandard, err := prepareImageVariant(standard, key)
	if err != nil {
		return nil, err
	}
	preparedThumbnail, err := prepareImageVariant(thumbnail, key)
	if err != nil {
		return nil, err
	}
	return &PreparedImage{
		Primary:   preparedPrimary,
		Standard:  preparedStandard,
		Thumbnail: preparedThumbnail,
		Width:     uint32(width),
		Height:    uint32(height),
	}, nil
}

func decodeImageConfig(raw []byte) (image.Config, string, error) {
	if len(raw) == 0 || len(raw) > MaxNativeUploadBytes {
		return image.Config{}, "", errors.New("invalid image size")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return image.Config{}, "", errors.New("unsupported image format")
	}
	edgeLimit := maxImageEdge
	pixelLimit := uint64(maxImagePixels)
	switch format {
	case "jpeg", "png":
	case "gif":
		edgeLimit = maxGIFEdge
	case "webp":
		edgeLimit = maxWebPEdge
		pixelLimit = maxWebPPixels
	default:
		return image.Config{}, "", errors.New("unsupported image format")
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > edgeLimit || config.Height > edgeLimit ||
		uint64(config.Width)*uint64(config.Height) > pixelLimit {
		return image.Config{}, "", errors.New("image dimensions exceed limit")
	}
	return config, format, nil
}

func imagePrimary(raw []byte, format string, oriented bool, width, height int, decoded image.Image) ([]byte, int, int, error) {
	if format == "jpeg" && !oriented && len(raw) <= maxImageVariant {
		return append([]byte(nil), raw...), width, height, nil
	}
	return fitJPEG(decoded, imagePrimaryEdge, maxImageVariant)
}

// jpegExifOrientation extracts EXIF tag 0x0112 (Orientation, 1..8) from APP1.
// Returns 1 when absent or malformed.
func jpegExifOrientation(raw []byte) uint16 {
	if len(raw) < 4 || raw[0] != 0xff || raw[1] != 0xd8 {
		return 1
	}
	pos := 2
	for pos+4 <= len(raw) {
		if raw[pos] != 0xff {
			return 1
		}
		for pos < len(raw) && raw[pos] == 0xff {
			pos++
		}
		if pos >= len(raw) {
			return 1
		}
		marker := raw[pos]
		pos++
		if marker == 0xd9 || marker == 0xda {
			return 1
		}
		if marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			continue
		}
		if pos+2 > len(raw) {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(raw[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(raw) {
			return 1
		}
		seg := raw[pos+2 : pos+segLen]
		pos += segLen
		if marker != 0xe1 || len(seg) < 14 || string(seg[:6]) != "Exif\x00\x00" {
			continue
		}
		tiff := seg[6:]
		var bo binary.ByteOrder
		switch string(tiff[:2]) {
		case "II":
			bo = binary.LittleEndian
		case "MM":
			bo = binary.BigEndian
		default:
			return 1
		}
		if bo.Uint16(tiff[2:4]) != 42 {
			return 1
		}
		ifdOff := int(bo.Uint32(tiff[4:8]))
		if ifdOff < 8 || ifdOff+2 > len(tiff) {
			return 1
		}
		count := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
		entryPos := ifdOff + 2
		for i := 0; i < count && entryPos+12 <= len(tiff); i++ {
			tag := bo.Uint16(tiff[entryPos : entryPos+2])
			typ := bo.Uint16(tiff[entryPos+2 : entryPos+4])
			cnt := bo.Uint32(tiff[entryPos+4 : entryPos+8])
			if tag == 0x0112 && typ == 3 && cnt == 1 {
				val := bo.Uint16(tiff[entryPos+8 : entryPos+10])
				if val >= 1 && val <= 8 {
					return val
				}
				return 1
			}
			entryPos += 12
		}
		return 1
	}
	return 1
}

func applyExifOrientation(img image.Image, orient uint16) image.Image {
	src := rgbaImage(img)
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dstW, dstH := w, h
	if orient >= 5 && orient <= 8 {
		dstW, dstH = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch orient {
			case 2: // flip horizontal
				dx, dy = w-1-x, y
			case 3: // rotate 180
				dx, dy = w-1-x, h-1-y
			case 4: // flip vertical
				dx, dy = x, h-1-y
			case 5: // transpose
				dx, dy = y, x
			case 6: // rotate 90 CW
				dx, dy = h-1-y, x
			case 7: // transverse
				dx, dy = h-1-y, w-1-x
			case 8: // rotate 270 CW
				dx, dy = y, w-1-x
			default:
				dx, dy = x, y
			}
			so := y*src.Stride + x*4
			do := dy*dst.Stride + dx*4
			copy(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	return dst
}

func validateVariantDimensions(width, height, standardWidth, standardHeight, thumbWidth, thumbHeight int) error {
	if width <= 0 || height <= 0 ||
		standardWidth <= 0 || standardHeight <= 0 || standardWidth > width || standardHeight > height ||
		thumbWidth <= 0 || thumbHeight <= 0 || thumbWidth > standardWidth || thumbHeight > standardHeight ||
		thumbWidth > 320 || thumbHeight > 320 {
		return errors.New("invalid image variant dimensions")
	}
	return nil
}

// fitJPEG downscales img to at most maxEdge and encodes JPEG copies at
// decreasing sizes and qualities until the result fits maxBytes.
func fitJPEG(img image.Image, maxEdge, maxBytes int) ([]byte, int, int, error) {
	rgba := rgbaImage(img)
	inputWidth, inputHeight := rgba.Bounds().Dx(), rgba.Bounds().Dy()
	inputEdge := maxInt(inputWidth, inputHeight)
	for _, candidate := range [...]int{maxEdge, maxEdge / 2, maxEdge / 4, maxEdge / 8} {
		edge := minInt(maxInt(candidate, 1), inputEdge)
		width, height := fitImageDimensions(inputWidth, inputHeight, edge)
		resized := resizeRGBA(rgba, width, height)
		for _, quality := range imageJPEGQualities {
			var out bytes.Buffer
			if err := jpeg.Encode(&out, resized, &jpeg.Options{Quality: quality}); err != nil {
				return nil, 0, 0, err
			}
			if out.Len() <= maxBytes {
				return out.Bytes(), width, height, nil
			}
		}
	}
	return nil, 0, 0, errors.New("image variant exceeds size limit")
}

func rgbaImage(img image.Image) *image.RGBA {
	bounds := img.Bounds()
	rgba := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(rgba, rgba.Bounds(), img, bounds.Min, draw.Src)
	return rgba
}

func fitImageDimensions(width, height, maxEdge int) (int, int) {
	if width <= maxEdge && height <= maxEdge {
		return width, height
	}
	if width >= height {
		return maxEdge, maxInt(1, height*maxEdge/width)
	}
	return maxInt(1, width*maxEdge/height), maxEdge
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// resizeRGBA averages each source rectangle so large reductions do not alias.
func resizeRGBA(src *image.RGBA, width, height int) *image.RGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if width == sw && height == sh {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	for dy := 0; dy < height; dy++ {
		y0 := dy * sh / height
		y1 := (dy + 1) * sh / height
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for dx := 0; dx < width; dx++ {
			x0 := dx * sw / width
			x1 := (dx + 1) * sw / width
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var red, green, blue, alpha, count uint64
			for y := y0; y < y1; y++ {
				row := src.Pix[y*src.Stride:]
				for x := x0; x < x1; x++ {
					pixel := row[x*4:]
					red += uint64(pixel[0])
					green += uint64(pixel[1])
					blue += uint64(pixel[2])
					alpha += uint64(pixel[3])
					count++
				}
			}
			offset := dy*dst.Stride + dx*4
			dst.Pix[offset] = uint8((red + count/2) / count)
			dst.Pix[offset+1] = uint8((green + count/2) / count)
			dst.Pix[offset+2] = uint8((blue + count/2) / count)
			dst.Pix[offset+3] = uint8((alpha + count/2) / count)
		}
	}
	return dst
}

func prepareImageVariant(raw, key []byte) (ImageVariant, error) {
	config, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width <= 0 || config.Height <= 0 ||
		config.Width > maxVariantEdge || config.Height > maxVariantEdge {
		return ImageVariant{}, errors.New("invalid image variant")
	}
	encrypted, err := EncryptECB(raw, key)
	if err != nil {
		return ImageVariant{}, err
	}
	digest := md5.Sum(raw)
	strong := sha256.Sum256(raw)
	return ImageVariant{
		Encrypted:         encrypted,
		PlaintextBytes:    uint32(len(raw)),
		Width:             uint32(config.Width),
		Height:            uint32(config.Height),
		MD5:               hex.EncodeToString(digest[:]),
		SHA256:            hex.EncodeToString(strong[:]),
		Checksum:          adler32Zero(raw),
		EncryptedChecksum: adler32Zero(encrypted),
	}, nil
}

// adler32Zero computes Adler-32 with zero initial state, matching the native
// image upload metadata.
func adler32Zero(data []byte) uint32 {
	var a, b uint32
	for _, value := range data {
		a = (a + uint32(value)) % 65521
		b = (b + a) % 65521
	}
	return b<<16 | a
}

// UploadImage submits the primary object and its embedded preview copies
// through p. The context bounds every exchange.
func UploadImage(ctx context.Context, p Poster, config wire.CDNConfig, prepared *PreparedImage) (UploadedImage, error) {
	if err := prepared.validate(); err != nil {
		return UploadedImage{}, err
	}
	total := len(prepared.Primary.Encrypted)
	if total == 0 || total >= MaxTransferBytes {
		return UploadedImage{}, errors.New("invalid prepared image")
	}
	fileID := ""
	for sequence := uint32(1); ; sequence++ {
		if err := ctx.Err(); err != nil {
			return UploadedImage{}, err
		}
		start := (int(sequence) - 1) * uploadChunkBytes
		if start >= total {
			break
		}
		end := start + uploadChunkBytes
		if end > total {
			end = total
		}
		chunk := prepared.Primary.Encrypted[start:end]
		fields, err := uploadFields(config, prepared.Primary, sequence, start, end-1, chunk)
		if err != nil {
			return UploadedImage{}, err
		}
		if start == 0 {
			addImageFields(fields, prepared)
		}
		reply, err := p.Post(ctx, "/uploadv3", fields)
		if err != nil {
			return UploadedImage{}, err
		}
		if err := validateUploadReply(reply, sequence, start, end-1, &fileID); err != nil {
			return UploadedImage{}, err
		}
	}
	if fileID == "" {
		return UploadedImage{}, errors.New("CDN upload returned no file identifier")
	}
	return UploadedImage{
		FileID:          fileID,
		StandardMD5:     prepared.Standard.MD5,
		StandardBytes:   prepared.Standard.PlaintextBytes,
		ThumbnailBytes:  prepared.Thumbnail.PlaintextBytes,
		ThumbnailWidth:  prepared.Thumbnail.Width,
		ThumbnailHeight: prepared.Thumbnail.Height,
	}, nil
}

// UploadImage submits one prepared image through the client's CDN carrier.
func (c *CDNClient) UploadImage(ctx context.Context, prepared *PreparedImage) (UploadedImage, error) {
	return UploadImage(ctx, c, c.config, prepared)
}

func (v ImageVariant) valid() bool {
	return len(v.Encrypted) > 0 && len(v.Encrypted) < MaxTransferBytes &&
		v.PlaintextBytes > 0 && v.PlaintextBytes <= maxImageVariant &&
		v.Width > 0 && v.Height > 0 && v.Width <= maxVariantEdge && v.Height <= maxVariantEdge &&
		hex32(v.MD5) && hexDigits(v.SHA256, 64)
}

func (v ImageVariant) validate(key []byte) error {
	if !v.valid() {
		return errors.New("invalid image variant")
	}
	raw, err := DecryptECB(v.Encrypted, key)
	if err != nil || len(raw) != int(v.PlaintextBytes) {
		return errors.New("invalid image variant")
	}
	digest := md5.Sum(raw)
	strong := sha256.Sum256(raw)
	config, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || uint32(config.Width) != v.Width || uint32(config.Height) != v.Height ||
		v.MD5 != hex.EncodeToString(digest[:]) || v.SHA256 != hex.EncodeToString(strong[:]) ||
		v.Checksum != adler32Zero(raw) || v.EncryptedChecksum != adler32Zero(v.Encrypted) {
		return errors.New("image variant metadata mismatch")
	}
	return nil
}

func (p *PreparedImage) validate() error {
	if p == nil || p.Primary == nil || p.Primary.Kind != MediaOriginal ||
		len(p.Primary.Encrypted) == 0 || len(p.Primary.Encrypted) >= MaxTransferBytes ||
		p.Primary.PlaintextBytes == 0 || p.Primary.PlaintextBytes > maxImageVariant ||
		len(p.Primary.AESKey) != 16 || len(p.Primary.FileKey) != 32 ||
		p.Width == 0 || p.Height == 0 || p.Width > maxImageEdge || p.Height > maxImageEdge {
		return errors.New("invalid prepared image")
	}
	raw, err := DecryptECB(p.Primary.Encrypted, p.Primary.AESKey)
	if err != nil || len(raw) != int(p.Primary.PlaintextBytes) {
		return errors.New("invalid prepared image")
	}
	digest := md5.Sum(raw)
	strong := sha256.Sum256(raw)
	config, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || uint32(config.Width) != p.Width || uint32(config.Height) != p.Height ||
		hex.EncodeToString(digest[:]) != p.Primary.MD5 ||
		hex.EncodeToString(strong[:]) != p.Primary.SHA256 {
		return errors.New("prepared image metadata mismatch")
	}
	if err := p.Standard.validate(p.Primary.AESKey); err != nil {
		return err
	}
	if err := p.Thumbnail.validate(p.Primary.AESKey); err != nil {
		return err
	}
	if p.Standard.Width > p.Width || p.Standard.Height > p.Height ||
		p.Thumbnail.Width > p.Standard.Width || p.Thumbnail.Height > p.Standard.Height ||
		p.Thumbnail.Width > 320 || p.Thumbnail.Height > 320 {
		return errors.New("invalid image variant dimensions")
	}
	return nil
}

func addImageFields(fields CdnFields, prepared *PreparedImage) {
	standard, thumbnail := prepared.Standard, prepared.Thumbnail
	fields["hasthumb"] = []byte("1")
	fields["thumbfiletype"] = []byte("3")
	fields["thumbtotalsize"] = []byte(strconv.Itoa(len(thumbnail.Encrypted)))
	fields["rawthumbsize"] = []byte(strconv.FormatUint(uint64(thumbnail.PlaintextBytes), 10))
	fields["thumbcrc"] = []byte(strconv.FormatUint(uint64(thumbnail.Checksum), 10))
	fields["encthumbcrc"] = []byte(strconv.FormatUint(uint64(thumbnail.EncryptedChecksum), 10))
	fields["rawthumbmd5"] = []byte(thumbnail.MD5)
	fields["thumbdata"] = append([]byte(nil), thumbnail.Encrypted...)
	fields["imgheight"] = []byte(strconv.FormatUint(uint64(prepared.Height), 10))
	fields["imgwidth"] = []byte(strconv.FormatUint(uint64(prepared.Width), 10))
	fields["midimgrawsize"] = []byte(strconv.FormatUint(uint64(standard.PlaintextBytes), 10))
	fields["midimgtotalsize"] = []byte(strconv.Itoa(len(standard.Encrypted)))
	fields["midimgchecksum"] = []byte(strconv.FormatUint(uint64(standard.Checksum), 10))
	fields["file_format"] = []byte("0")
	fields["mid_format"] = []byte("0")
	fields["midimgmd5"] = []byte(standard.MD5)
	fields["midimgdata"] = append([]byte(nil), standard.Encrypted...)
}

// ImageXML renders the local type-3 image message content. All URL fields
// reference the one uploaded object.
func ImageXML(prepared *PreparedImage, uploaded UploadedImage) (string, error) {
	if prepared == nil || len(prepared.Primary.AESKey) != 16 || !hex32(prepared.Standard.MD5) {
		return "", errors.New("invalid image upload")
	}
	if uploaded.FileID == "" || len(uploaded.FileID) > 8192 || !utf8.ValidString(uploaded.FileID) ||
		uploaded.StandardBytes == 0 || uploaded.ThumbnailBytes == 0 ||
		uploaded.StandardBytes != prepared.Standard.PlaintextBytes ||
		uploaded.ThumbnailBytes != prepared.Thumbnail.PlaintextBytes ||
		uploaded.ThumbnailWidth != prepared.Thumbnail.Width ||
		uploaded.ThumbnailHeight != prepared.Thumbnail.Height ||
		uploaded.ThumbnailWidth == 0 || uploaded.ThumbnailHeight == 0 ||
		uploaded.ThumbnailWidth > 320 || uploaded.ThumbnailHeight > 320 {
		return "", errors.New("invalid image upload")
	}
	if !hex32(uploaded.StandardMD5) || !strings.EqualFold(uploaded.StandardMD5, prepared.Standard.MD5) {
		return "", errors.New("invalid image MD5")
	}
	for _, r := range uploaded.FileID {
		if unicode.IsControl(r) {
			return "", errors.New("invalid image file identifier")
		}
	}
	key := hex.EncodeToString(prepared.Primary.AESKey)
	var builder strings.Builder
	builder.WriteString(`<msg><img aeskey="`)
	builder.WriteString(key)
	builder.WriteString(`" encryver="1" cdnbigimgurl="" cdnmidimgurl="`)
	builder.WriteString(imageXMLReplacer.Replace(uploaded.FileID))
	builder.WriteString(`" cdnthumburl="`)
	builder.WriteString(imageXMLReplacer.Replace(uploaded.FileID))
	builder.WriteString(`" cdnthumbaeskey="`)
	builder.WriteString(key)
	builder.WriteString(`" md5="`)
	builder.WriteString(strings.ToLower(uploaded.StandardMD5))
	builder.WriteString(`" hdlength="0" length="`)
	builder.WriteString(strconv.FormatUint(uint64(uploaded.StandardBytes), 10))
	builder.WriteString(`" cdnthumblength="`)
	builder.WriteString(strconv.FormatUint(uint64(uploaded.ThumbnailBytes), 10))
	builder.WriteString(`" cdnthumbwidth="`)
	builder.WriteString(strconv.FormatUint(uint64(uploaded.ThumbnailWidth), 10))
	builder.WriteString(`" cdnthumbheight="`)
	builder.WriteString(strconv.FormatUint(uint64(uploaded.ThumbnailHeight), 10))
	builder.WriteString(`"/></msg>`)
	if builder.Len() > 256<<10 {
		return "", errors.New("image XML exceeds limit")
	}
	return builder.String(), nil
}

var imageXMLReplacer = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	`"`, "&quot;",
	"'", "&apos;",
)
