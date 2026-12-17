package media

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"strconv"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

type fakeCDNPoster struct {
	fn func(path string, fields CdnFields) (CdnFields, error)
}

func (f fakeCDNPoster) Post(_ context.Context, path string, fields CdnFields) (CdnFields, error) {
	return f.fn(path, fields)
}

func TestDownloadMultiRangeDecryptAndVerify(t *testing.T) {
	plain := bytes.Repeat([]byte("hello-cdn-media!"), 6000) // ~96 KiB (> 1 chunk)
	key := bytes.Repeat([]byte{0x42}, 16)
	cipher, err := EncryptECB(plain, key)
	if err != nil {
		t.Fatal(err)
	}
	sum := md5.Sum(plain)
	md5Hex := hex.EncodeToString(sum[:])

	var calls int
	poster := fakeCDNPoster{fn: func(path string, fields CdnFields) (CdnFields, error) {
		calls++
		if path != "/download" {
			t.Fatalf("unexpected path %q", path)
		}
		start, _ := strconv.Atoi(string(fields["rangestart"]))
		end, _ := strconv.Atoi(string(fields["rangeend"]))
		if end >= len(cipher) {
			end = len(cipher) - 1
		}
		return CdnFields{
			"retcode":    []byte("0"),
			"seq":        fields["seq"],
			"totalsize":  []byte(strconv.Itoa(len(cipher))),
			"rangestart": []byte(strconv.Itoa(start)),
			"rangeend":   []byte(strconv.Itoa(end)),
			"filedata":   cipher[start : end+1],
		}, nil
	}}
	conf := wire.CDNConfig{
		Version:       1,
		UIN:           42,
		ClientVersion: 1,
		ClientOSType:  "UnifiedPCLinux",
		AuthKey:       []byte("auth"),
		ServerIPs:     []string{"8.8.8.8"},
	}
	exp := uint64(len(plain))
	got, err := Download(context.Background(), poster, conf, DownloadDescriptor{
		FileID:        "cdn-file-1",
		AESKey:        key,
		Kind:          MediaFile,
		ExpectedBytes: &exp,
		ExpectedMD5:   md5Hex,
		StrictSize:    true,
	})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 range calls, got %d", calls)
	}
	if !bytes.Equal(got.Bytes, plain) || got.MD5 != md5Hex {
		t.Fatalf("decrypted mismatch: len=%d md5=%s", len(got.Bytes), got.MD5)
	}
}

func TestXMLParsers(t *testing.T) {
	keyHex := strings.Repeat("ab", 16)
	imgXML := `<msg><img aeskey="` + keyHex + `" cdnbigimgurl="big1" cdnmidimgurl="mid1" cdnthumburl="th1" hdlength="100" length="50" cdnthumblength="10" md5="` + strings.Repeat("1", 32) + `" /></msg>`
	im, err := ParseImageMessageXML(imgXML)
	if err != nil || im.BigFileID != "big1" || im.MidFileID != "mid1" || im.ThumbFileID != "th1" || im.HDLength != 100 {
		t.Fatalf("image xml = %+v, %v", im, err)
	}

	fileXML := `<msg><appmsg><title>doc.pdf</title><type>6</type><md5>` + strings.Repeat("2", 32) + `</md5><appattach><totallen>4096</totallen><fileext>pdf</fileext><cdnattachurl>att1</cdnattachurl><aeskey>` + keyHex + `</aeskey></appattach></appmsg></msg>`
	fm, err := ParseFileMessageXML(fileXML)
	if err != nil || fm.Title != "doc.pdf" || fm.FileID != "att1" || fm.TotalLen != 4096 {
		t.Fatalf("file xml = %+v, %v", fm, err)
	}

	vidXML := `<msg><videomsg aeskey="` + keyHex + `" cdnvideourl="vid1" length="8192" playlength="9" md5="` + strings.Repeat("3", 32) + `" /></msg>`
	vm, err := ParseVideoMessageXML(vidXML)
	if err != nil || vm.FileID != "vid1" || vm.Length != 8192 || vm.PlayLength != 9 {
		t.Fatalf("video xml = %+v, %v", vm, err)
	}

	voiceXML := `<msg><voicemsg voiceurl="vc1" aeskey="` + keyHex + `" length="2048" voicelength="3500" voiceformat="4" /></msg>`
	vcm, err := ParseVoiceMessageXML(voiceXML)
	if err != nil || vcm.VoiceURL != "vc1" || vcm.Length != 2048 || vcm.VoiceLength != 3500 {
		t.Fatalf("voice xml = %+v, %v", vcm, err)
	}
}

func TestSILKFramingValidation(t *testing.T) {
	var valid bytes.Buffer
	valid.WriteByte(2)
	valid.WriteString("#!SILK_V3")
	_ = binary.Write(&valid, binary.LittleEndian, int16(4))
	valid.Write([]byte{1, 2, 3, 4})
	_ = binary.Write(&valid, binary.LittleEndian, int16(0))  // DTX silence frame
	_ = binary.Write(&valid, binary.LittleEndian, int16(-1)) // EOF

	dur, err := ValidateSILKFraming(valid.Bytes())
	if err != nil || dur != 40 {
		t.Fatalf("ValidateSILKFraming = %d, %v", dur, err)
	}
	// Headerless SILK gets normalized with leading 0x02.
	norm, ndur, err := NormalizeSILKForUpload(valid.Bytes()[1:])
	if err != nil || ndur != 40 || norm[0] != 2 {
		t.Fatalf("NormalizeSILKForUpload = len=%d dur=%d err=%v", len(norm), ndur, err)
	}
	if _, err := ValidateSILKFraming([]byte("not-silk")); err == nil {
		t.Fatal("expected error for non-SILK bytes")
	}
}

func TestVideoInspectionAndUpload(t *testing.T) {
	box := func(kind string, payload []byte) []byte {
		var b bytes.Buffer
		_ = binary.Write(&b, binary.BigEndian, uint32(len(payload)+8))
		b.WriteString(kind)
		b.Write(payload)
		return b.Bytes()
	}
	// Build mvhd v0 with timescale=1000, duration=7000 -> 7 seconds.
	mvhd := make([]byte, 20)
	binary.BigEndian.PutUint32(mvhd[12:16], 1000)
	binary.BigEndian.PutUint32(mvhd[16:20], 7000)
	moov := box("moov", box("mvhd", mvhd))
	ftyp := box("ftyp", []byte("isom\x00\x00\x02\x00"))
	mdat := box("mdat", bytes.Repeat([]byte{0x11}, 64))
	mp4 := append(append(ftyp, moov...), mdat...)

	mime, err := InspectVideoContainer(mp4)
	if err != nil || mime != "video/mp4" {
		t.Fatalf("InspectVideoContainer = %q, %v", mime, err)
	}
	prep, err := NewPreparedVideo(mp4, "clip.mp4", "alice", nil, 0)
	if err != nil {
		t.Fatalf("NewPreparedVideo: %v", err)
	}
	if prep.PlaySeconds != 7 || prep.ThumbWidth != 160 || prep.ThumbHeight != 120 {
		t.Fatalf("unexpected prepared video: play=%d thumb=%dx%d", prep.PlaySeconds, prep.ThumbWidth, prep.ThumbHeight)
	}
	var seqs int
	poster := fakeCDNPoster{fn: func(path string, fields CdnFields) (CdnFields, error) {
		seqs++
		fid := "vid-file-id"
		if string(fields["filetype"]) == "3" {
			fid = "thumb-file-id"
		}
		return CdnFields{
			"retcode":    []byte("0"),
			"seq":        fields["seq"],
			"rangestart": fields["rangestart"],
			"rangeend":   fields["rangeend"],
			"fileid":     []byte(fid),
		}, nil
	}}
	conf := wire.CDNConfig{Version: 1, UIN: 42, ClientVersion: 1, ClientOSType: "Linux", AuthKey: []byte("k"), ServerIPs: []string{"8.8.8.8"}}
	up, err := UploadVideo(context.Background(), poster, conf, prep)
	if err != nil || up.Video.FileID != "vid-file-id" || up.Thumbnail.FileID != "thumb-file-id" {
		t.Fatalf("UploadVideo = %+v, %v", up, err)
	}
	xmlText, err := VideoXML(prep, up)
	if err != nil || !strings.Contains(xmlText, `playlength="7"`) || !strings.Contains(xmlText, `cdnvideourl="vid-file-id"`) {
		t.Fatalf("VideoXML = %q, %v", xmlText, err)
	}
}

func TestLargeFileFourPhaseUpload(t *testing.T) {
	// Synthesize a prepared large-file payload without allocating 26 MiB if possible;
	// here 25 MiB + 64 bytes is fast and exercises the real size boundary.
	raw := bytes.Repeat([]byte("L"), MaxTransferBytes+64)
	prep, err := NewPreparedLargeUpload(raw, "big.bin", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if prep.Kind != MediaLargeFile {
		t.Fatalf("expected MediaLargeFile, got %d", prep.Kind)
	}
	var phases []string
	var totalAck uint64
	poster := fakeCDNPoster{fn: func(path string, fields CdnFields) (CdnFields, error) {
		parts := strings.Split(path, "/")
		phase := parts[len(parts)-1]
		phases = append(phases, phase)
		switch phase {
		case "apply":
			return CdnFields{
				"retcode":     []byte("0"),
				"seq":         fields["seq"],
				"ver":         []byte("1"),
				"hit":         []byte("0"),
				"type":        []byte("7"),
				"num":         []byte("1"),
				"type_0":      []byte("7"),
				"fin_0":       []byte("0"),
				"blocksize_0": []byte(strconv.Itoa(1024 * 1024)),
				"upinfo_0":    []byte("up-token"),
			}, nil
		case "uploadblock":
			totalAck += uint64(len(fields["blockdata"]))
			return CdnFields{
				"retcode": []byte("0"),
				"seq":     fields["seq"],
				"ver":     []byte("1"),
				"offset":  []byte(strconv.FormatUint(totalAck, 10)),
				"fin":     []byte("0"),
				"etag":    []byte("etag-" + string(fields["offset"])),
			}, nil
		case "fin":
			return CdnFields{
				"retcode": []byte("0"),
				"seq":     fields["seq"],
				"ver":     []byte("1"),
				"upinfo":  []byte("fin-token"),
			}, nil
		case "complete":
			return CdnFields{
				"retcode": []byte("0"),
				"seq":     fields["seq"],
				"ver":     []byte("1"),
				"fileid":  []byte("large-file-id-99"),
			}, nil
		default:
			return nil, errors.New("unexpected phase: " + phase)
		}
	}}
	conf := wire.CDNConfig{
		Version:       1,
		UIN:           999,
		ClientVersion: 1,
		ClientOSType:  "Linux",
		AuthKey:       []byte("auth"),
		ServerIPs:     []string{"8.8.8.8"},
		FrontID:       1001,
		Location:      &wire.CDNLocation{Province: 1, City: 2, ISP: 3},
	}
	up, err := UploadLargeFile(context.Background(), poster, conf, prep, 12345)
	if err != nil {
		t.Fatalf("UploadLargeFile: %v", err)
	}
	if up.FileID != "large-file-id-99" {
		t.Fatalf("fileid = %q", up.FileID)
	}
	if phases[0] != "apply" || phases[len(phases)-2] != "fin" || phases[len(phases)-1] != "complete" {
		t.Fatalf("unexpected phase order: %v", phases)
	}
}

func TestJPEGExifOrientationNormalized(t *testing.T) {
	// Create a 40x20 JPEG and inject an APP1 EXIF Orientation=6 (rotate 90 CW -> 20x40).
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	raw := jpg.Bytes()
	// Build minimal APP1 Exif header with little-endian IFD0 containing tag 0x0112 = 6.
	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))      // IFD0 offset
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))      // 1 entry
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x0112)) // Orientation
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(3))      // SHORT
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(1))      // count
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(6))      // Rotate 90 CW
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0))      // padding
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))      // next IFD
	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var app1 bytes.Buffer
	app1.Write([]byte{0xff, 0xe1})
	_ = binary.Write(&app1, binary.BigEndian, uint16(len(payload)+2))
	app1.Write(payload)

	withExif := make([]byte, 0, len(raw)+app1.Len())
	withExif = append(withExif, raw[:2]...) // SOI
	withExif = append(withExif, app1.Bytes()...)
	withExif = append(withExif, raw[2:]...)

	if got := jpegExifOrientation(withExif); got != 6 {
		t.Fatalf("jpegExifOrientation = %d, want 6", got)
	}
	prep, err := NewPreparedImage(withExif, "photo.jpg", "alice")
	if err != nil {
		t.Fatalf("NewPreparedImage: %v", err)
	}
	if prep.Width != 20 || prep.Height != 40 {
		t.Fatalf("expected rotated 20x40, got %dx%d", prep.Width, prep.Height)
	}
}
