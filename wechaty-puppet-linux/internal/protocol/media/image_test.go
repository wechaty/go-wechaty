package media

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

func gradientImage(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(x * 255 / maxInt(width, 1)),
				G: uint8(y * 255 / maxInt(height, 1)),
				B: 128,
				A: 255,
			})
		}
	}
	return img
}

func noiseImage(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	state := uint32(1)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			state = state*1664525 + 1013904223
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(state >> 24), G: uint8(state >> 16), B: uint8(state >> 8), A: 255,
			})
		}
	}
	return img
}

func encodeTestJPEG(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestNewPreparedImageJPEG(t *testing.T) {
	raw := encodeTestJPEG(t, gradientImage(1000, 500), 80)
	if len(raw) > maxImageVariant {
		t.Fatalf("test source = %d bytes, want unchanged-source case", len(raw))
	}
	prepared, err := NewPreparedImage(raw, "photo.jpg", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(prepared.Primary.Encrypted, mustEncrypt(t, raw, prepared.Primary.AESKey)) {
		t.Fatal("primary does not match the source")
	}
	if prepared.Primary.Kind != MediaOriginal || prepared.Width != 1000 || prepared.Height != 500 {
		t.Fatalf("primary = %+v, %dx%d", prepared.Primary, prepared.Width, prepared.Height)
	}
	if prepared.Standard.Width != 640 || prepared.Standard.Height != 320 ||
		prepared.Thumbnail.Width != 160 || prepared.Thumbnail.Height != 80 {
		t.Fatalf("variants = %dx%d / %dx%d", prepared.Standard.Width, prepared.Standard.Height,
			prepared.Thumbnail.Width, prepared.Thumbnail.Height)
	}
	for name, variant := range map[string]ImageVariant{
		"standard": prepared.Standard, "thumbnail": prepared.Thumbnail,
	} {
		if variant.PlaintextBytes > maxImageVariant || variant.MD5 == "" || variant.SHA256 == "" {
			t.Fatalf("%s = %+v", name, variant)
		}
		plain := mustDecrypt(t, variant.Encrypted, prepared.Primary.AESKey)
		digest := md5.Sum(plain)
		if variant.MD5 != hex.EncodeToString(digest[:]) ||
			variant.Checksum != adler32Zero(plain) ||
			variant.EncryptedChecksum != adler32Zero(variant.Encrypted) {
			t.Fatalf("%s metadata mismatch", name)
		}
		if config, err := jpeg.DecodeConfig(bytes.NewReader(plain)); err != nil ||
			uint32(config.Width) != variant.Width || uint32(config.Height) != variant.Height {
			t.Fatalf("%s dims = %+v, %v", name, config, err)
		}
	}
	if prepared.Primary.FileName != "photo.jpg" || prepared.Primary.Destination != "alice" {
		t.Fatalf("primary metadata = %+v", prepared.Primary)
	}
}

func TestNewPreparedImageReencodesLargeAndPNG(t *testing.T) {
	cases := []struct {
		name   string
		width  int
		height int
		raw    []byte
	}{
		{"large jpeg", 2000, 1000, encodeTestJPEG(t, noiseImage(2000, 1000), 95)},
		{"png", 300, 200, mustPNG(t, gradientImage(300, 200))},
		{"gif", 64, 32, mustGIF(t, gradientImage(64, 32))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prepared, err := NewPreparedImage(c.raw, "image.bin", "alice")
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(prepared.Primary.Encrypted, mustEncrypt(t, c.raw, prepared.Primary.AESKey)) {
				t.Fatal("source was not re-encoded")
			}
			if c.name == "large jpeg" && (prepared.Width > imagePrimaryEdge ||
				prepared.Height > imagePrimaryEdge) {
				t.Fatalf("primary dims = %dx%d", prepared.Width, prepared.Height)
			}
			if prepared.Standard.Width > imageStandardEdge || prepared.Standard.Height > imageStandardEdge ||
				prepared.Thumbnail.Width > imageThumbEdge || prepared.Thumbnail.Height > imageThumbEdge {
				t.Fatalf("variants = %dx%d / %dx%d", prepared.Standard.Width, prepared.Standard.Height,
					prepared.Thumbnail.Width, prepared.Thumbnail.Height)
			}
		})
	}
}

func TestNewPreparedImageInvalid(t *testing.T) {
	prepared := mustPreparedImage(t)
	if _, err := NewPreparedImage(prepared.Primary.Encrypted, "photo.jpg", "alice"); err == nil {
		t.Fatal("encrypted bytes accepted")
	}
	if _, err := NewPreparedImage(nil, "photo.jpg", "alice"); err == nil {
		t.Fatal("empty image accepted")
	}
	if _, err := NewPreparedImage([]byte("RIFF0000WEBPVP8 "), "photo.webp", "alice"); err == nil {
		t.Fatal("webp accepted")
	}
	wide := mustPNG(t, gradientImage(32769, 1))
	if _, err := NewPreparedImage(wide, "wide.png", "alice"); err == nil {
		t.Fatal("oversized edge accepted")
	}
	raw := mustPNG(t, gradientImage(10, 10))
	if _, err := NewPreparedImage(raw, "../photo.png", "alice"); err == nil {
		t.Fatal("invalid filename accepted")
	}
	if _, err := NewPreparedImage(raw, "photo.png", "bad recipient"); err == nil {
		t.Fatal("invalid destination accepted")
	}
}

func TestAdler32Zero(t *testing.T) {
	if got := adler32Zero([]byte("hello")); got != 0x06270214 {
		t.Fatalf("adler32 = %#x", got)
	}
}

func TestUploadImage(t *testing.T) {
	prepared := mustPreparedImage(t)
	poster := &fakePoster{}
	result, err := UploadImage(context.Background(), poster, uploadConfig(), prepared)
	if err != nil {
		t.Fatal(err)
	}
	if result.FileID != "file-id" || result.StandardMD5 != prepared.Standard.MD5 ||
		result.StandardBytes != prepared.Standard.PlaintextBytes ||
		result.ThumbnailBytes != prepared.Thumbnail.PlaintextBytes ||
		result.ThumbnailWidth != prepared.Thumbnail.Width ||
		result.ThumbnailHeight != prepared.Thumbnail.Height {
		t.Fatalf("result = %+v", result)
	}
	if len(poster.fields) != 1 {
		t.Fatalf("requests = %d", len(poster.fields))
	}
	fields := poster.fields[0]
	for key, want := range map[string]string{
		"filetype":      "1",
		"hasthumb":      "1",
		"thumbfiletype": "3",
		"midimgrawsize": strconvUint(uint64(prepared.Standard.PlaintextBytes)),
		"imgwidth":      strconvUint(uint64(prepared.Width)),
		"imgheight":     strconvUint(uint64(prepared.Height)),
		"rawthumbmd5":   prepared.Thumbnail.MD5,
		"midimgmd5":     prepared.Standard.MD5,
	} {
		if string(fields[key]) != want {
			t.Fatalf("%s = %q, want %q", key, fields[key], want)
		}
	}
	if !bytes.Equal(fields["thumbdata"], prepared.Thumbnail.Encrypted) ||
		!bytes.Equal(fields["midimgdata"], prepared.Standard.Encrypted) ||
		string(fields["thumbcrc"]) != strconvUint(uint64(prepared.Thumbnail.Checksum)) ||
		string(fields["encthumbcrc"]) != strconvUint(uint64(prepared.Thumbnail.EncryptedChecksum)) {
		t.Fatal("embedded variants differ")
	}

	poster = &fakePoster{reply: func(CdnFields) (CdnFields, error) {
		return CdnFields{"retcode": []byte("7")}, nil
	}}
	_, err = UploadImage(context.Background(), poster, uploadConfig(), prepared)
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 7 {
		t.Fatalf("rejection = %v", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	poster = &fakePoster{}
	if _, err := UploadImage(cancelled, poster, uploadConfig(), prepared); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled upload = %v", err)
	}
	if len(poster.fields) != 0 {
		t.Fatal("cancelled upload posted")
	}
	if _, err := UploadImage(context.Background(), &fakePoster{}, uploadConfig(), nil); err == nil {
		t.Fatal("nil image accepted")
	}
	tampered := *prepared
	tampered.Standard.MD5 = strings.Repeat("0", 32)
	if _, err := UploadImage(context.Background(), &fakePoster{}, uploadConfig(), &tampered); err == nil {
		t.Fatal("mismatched variant metadata accepted")
	}
	tampered = *prepared
	tampered.Standard.Encrypted = append([]byte(nil), prepared.Standard.Encrypted...)
	tampered.Standard.Encrypted[0] ^= 0xff
	if _, err := UploadImage(context.Background(), &fakePoster{}, uploadConfig(), &tampered); err == nil {
		t.Fatal("tampered variant accepted")
	}
}

func TestImageXML(t *testing.T) {
	prepared := mustPreparedImage(t)
	uploaded := UploadedImage{
		FileID:          "image-id",
		StandardMD5:     prepared.Standard.MD5,
		StandardBytes:   prepared.Standard.PlaintextBytes,
		ThumbnailBytes:  prepared.Thumbnail.PlaintextBytes,
		ThumbnailWidth:  prepared.Thumbnail.Width,
		ThumbnailHeight: prepared.Thumbnail.Height,
	}
	content, err := ImageXML(prepared, uploaded)
	if err != nil {
		t.Fatal(err)
	}
	key := hex.EncodeToString(prepared.Primary.AESKey)
	want := `<msg><img aeskey="` + key + `" encryver="1" cdnbigimgurl="" cdnmidimgurl="image-id"` +
		` cdnthumburl="image-id" cdnthumbaeskey="` + key + `" md5="` + prepared.Standard.MD5 +
		`" hdlength="0" length="` + strconvUint(uint64(uploaded.StandardBytes)) +
		`" cdnthumblength="` + strconvUint(uint64(uploaded.ThumbnailBytes)) +
		`" cdnthumbwidth="` + strconvUint(uint64(uploaded.ThumbnailWidth)) +
		`" cdnthumbheight="` + strconvUint(uint64(uploaded.ThumbnailHeight)) + `"/></msg>`
	if content != want {
		t.Fatalf("content = %q\nwant   = %q", content, want)
	}

	uploaded.FileID = `a&"<b>`
	content, err = ImageXML(prepared, uploaded)
	if err != nil || !strings.Contains(content, `cdnmidimgurl="a&amp;&quot;&lt;b&gt;"`) {
		t.Fatalf("escaped = %q, %v", content, err)
	}

	for name, mutate := range map[string]func(*UploadedImage){
		"empty file id":   func(u *UploadedImage) { u.FileID = "" },
		"control file id": func(u *UploadedImage) { u.FileID = "bad\nid" },
		"md5 mismatch":    func(u *UploadedImage) { u.StandardMD5 = strings.Repeat("0", 32) },
		"bytes mismatch":  func(u *UploadedImage) { u.StandardBytes++ },
		"thumb mismatch":  func(u *UploadedImage) { u.ThumbnailWidth++ },
	} {
		t.Run(name, func(t *testing.T) {
			uploaded := UploadedImage{
				FileID:          "image-id",
				StandardMD5:     prepared.Standard.MD5,
				StandardBytes:   prepared.Standard.PlaintextBytes,
				ThumbnailBytes:  prepared.Thumbnail.PlaintextBytes,
				ThumbnailWidth:  prepared.Thumbnail.Width,
				ThumbnailHeight: prepared.Thumbnail.Height,
			}
			mutate(&uploaded)
			if _, err := ImageXML(prepared, uploaded); err == nil {
				t.Fatal("invalid upload accepted")
			}
		})
	}
}

func TestNewPreparedImageTallScreenshot(t *testing.T) {
	tall := image.NewRGBA(image.Rect(0, 0, 100, 9000))
	prepared, err := NewPreparedImage(mustPNG(t, tall), "scroll.png", "alice")
	if err != nil {
		t.Fatalf("tall screenshot rejected: %v", err)
	}
	if prepared.Height > imagePrimaryEdge || prepared.Width == 0 {
		t.Fatalf("primary dims = %dx%d", prepared.Width, prepared.Height)
	}
}

func mustPreparedImage(t *testing.T) *PreparedImage {
	t.Helper()
	prepared, err := NewPreparedImage(encodeTestJPEG(t, gradientImage(320, 200), 80), "photo.jpg", "alice")
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

func mustEncrypt(t *testing.T, raw, key []byte) []byte {
	t.Helper()
	encrypted, err := EncryptECB(raw, key)
	if err != nil {
		t.Fatal(err)
	}
	return encrypted
}

func mustDecrypt(t *testing.T, encrypted, key []byte) []byte {
	t.Helper()
	raw, err := DecryptECB(encrypted, key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mustPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func mustGIF(t *testing.T, img image.Image) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := gif.Encode(&out, img, nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
