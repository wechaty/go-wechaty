package puppetlinux

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet/filebox"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

func testImagePayload(t *testing.T, format string, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 64, A: 255})
		}
	}
	var out bytes.Buffer
	var err error
	switch format {
	case "jpeg":
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: 80})
	case "png":
		err = png.Encode(&out, img)
	case "gif":
		err = gif.Encode(&out, img, nil)
	default:
		t.Fatalf("unknown format %q", format)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func fileTestBox(t *testing.T, name string, data []byte) *filebox.FileBox {
	t.Helper()
	return filebox.FromBase64(base64.StdEncoding.EncodeToString(data), filebox.WithName(name))
}

func TestMessageSendFile(t *testing.T) {
	const content = `<appmsg appid="" sdkver="0"><title>report.txt</title><type>6</type>` +
		`<appmd5></appmd5></appmsg><fromusername>wxid_synthetic</fromusername>`
	runtime := &fakeRuntime{fileResult: driver.FileSendReceipt{
		AppSendReceipt: driver.AppSendReceipt{
			Accepted:        true,
			ServerMessageID: syncString("999"),
			ClientIDMatches: true,
		},
		Content: content,
	}}
	p, err := newWithDriver(Options{DisableSync: true, MediaTimeout: 2 * time.Minute}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	data := []byte("hello file")
	id, err := p.MessageSendFile("alice", fileTestBox(t, "report.txt", data))
	if err != nil {
		t.Fatal(err)
	}
	if id == "" || runtime.fileDestination != "alice" || runtime.fileName != "report.txt" ||
		!bytes.Equal(runtime.fileData, data) || runtime.fileKey == "" ||
		runtime.fileCreatedAt.IsZero() || runtime.fileCalls != 1 {
		t.Fatalf("send = %q, %+v", id, runtime)
	}
	if remaining := time.Until(runtime.fileDeadline); remaining <= 0 || remaining > 2*time.Minute {
		t.Fatalf("media deadline remaining = %v", remaining)
	}
	raw, err := p.MessageRawPayload(id)
	if err != nil {
		t.Fatal(err)
	}
	if raw.Type != schemas.MessageTypeAttachment || raw.TalkerId != "wxid_synthetic" ||
		raw.RoomId != "" || !strings.HasPrefix(raw.Text, "<msg><appmsg") ||
		!strings.HasSuffix(raw.Text, "</fromusername></msg>") {
		t.Fatalf("raw = %+v", raw)
	}
	stored, ok := p.store.get(id)
	if !ok || stored.Type != 49 || stored.LocalType != "49" || stored.ServerID == nil ||
		*stored.ServerID != "999" || stored.Peer == nil || *stored.Peer != "alice" ||
		stored.Outgoing == nil || !*stored.Outgoing {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestMessageSendFileFromFile(t *testing.T) {
	runtime := &fakeRuntime{fileResult: driver.FileSendReceipt{
		AppSendReceipt: driver.AppSendReceipt{
			Accepted:        true,
			ServerMessageID: syncString("5"),
			ClientIDMatches: true,
		},
		Content: "<appmsg/>",
	}}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	path := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(path, []byte("disk data"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := p.MessageSendFile("alice", filebox.FromFile(path))
	if err != nil {
		t.Fatal(err)
	}
	if id == "" || runtime.fileName != "report.txt" || string(runtime.fileData) != "disk data" {
		t.Fatalf("send = %q, %+v", id, runtime)
	}
}

func TestMessageSendFileWithoutRuntime(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.MessageSendFile("alice", fileTestBox(t, "report.txt", []byte("data"))); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("error = %v", err)
	}
	if _, err := p.MessageSendFile("alice", nil); !errors.Is(err, ErrInvalidFile) {
		t.Fatalf("invalid error = %v", err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

func TestMessageSendFileInvalid(t *testing.T) {
	cases := []struct {
		name        string
		destination string
		box         *filebox.FileBox
		want        error
	}{
		{"nil box", "alice", nil, ErrInvalidFile},
		{"empty destination", "", fileTestBox(t, "report.txt", []byte("data")), ErrInvalidFile},
		{"invalid destination", "bad\nid", fileTestBox(t, "report.txt", []byte("data")), ErrInvalidFile},
		{"empty name", "alice", &filebox.FileBox{}, ErrInvalidFile},
		{"path name", "alice", fileTestBox(t, "dir/report.txt", []byte("data")), ErrInvalidFile},
		{"control name", "alice", fileTestBox(t, "bad\x01name", []byte("data")), ErrInvalidFile},
		{"long name", "alice", fileTestBox(t, strings.Repeat("a", maxFileSendNameBytes+1), []byte("data")), ErrInvalidFile},
		{"empty data", "alice", filebox.FromBase64("", filebox.WithName("empty.bin")), ErrInvalidFile},
		{"oversized", "alice", filebox.FromStream(io.LimitReader(zeroReader{}, maxFileSendBytes+1), filebox.WithName("big.bin")), ErrInvalidFile},
		{"url box", "alice", filebox.FromUrl("https://example.invalid/file.bin"), ErrUnsupported},
		{"uuid box", "alice", filebox.FromUuid("synthetic-uuid", filebox.WithName("report.txt")), ErrUnsupported},
		{"bmp image", "alice", fileTestBox(t, "photo.bmp", []byte("BM\x36\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00")), ErrUnsupported},
		{"video", "alice", fileTestBox(t, "clip.mp4", []byte("data")), ErrUnsupported},
		{"audio", "alice", fileTestBox(t, "song.mp3", []byte("data")), ErrUnsupported},
		{"silk", "alice", fileTestBox(t, "voice.sil", []byte("data")), ErrUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			if _, err := p.MessageSendFile(c.destination, c.box); !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
			if runtime.fileCalls != 0 || runtime.imageCalls != 0 {
				t.Fatalf("invalid file was submitted: %d, %d", runtime.fileCalls, runtime.imageCalls)
			}
		})
	}
}

func TestMessageSendImage(t *testing.T) {
	const content = `<msg><img aeskey="00112233445566778899aabbccddeeff" encryver="1" /></msg>`
	for _, format := range []string{"jpeg", "png", "gif"} {
		t.Run(format, func(t *testing.T) {
			runtime := &fakeRuntime{imageResult: driver.ImageSendReceipt{
				AppSendReceipt: driver.AppSendReceipt{
					Accepted:        true,
					ServerMessageID: syncString("999"),
					ClientIDMatches: true,
				},
				Content: content,
			}}
			p, err := newWithDriver(Options{DisableSync: true, MediaTimeout: 2 * time.Minute}, driverConfig{account: runtime})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			data := testImagePayload(t, format, 40, 30)
			id, err := p.MessageSendFile("alice", fileTestBox(t, "photo."+format, data))
			if err != nil {
				t.Fatal(err)
			}
			if id == "" || runtime.imageCalls != 1 || runtime.fileCalls != 0 ||
				runtime.imageDestination != "alice" || runtime.imageName != "photo."+format ||
				!bytes.Equal(runtime.imageData, data) || runtime.imageKey == "" ||
				runtime.imageCreatedAt.IsZero() {
				t.Fatalf("send = %q, %+v", id, runtime)
			}
			if remaining := time.Until(runtime.imageDeadline); remaining <= 0 || remaining > 2*time.Minute {
				t.Fatalf("media deadline remaining = %v", remaining)
			}
			raw, err := p.MessageRawPayload(id)
			if err != nil {
				t.Fatal(err)
			}
			if raw.Type != schemas.MessageTypeImage || raw.TalkerId != "wxid_synthetic" ||
				raw.Text != content {
				t.Fatalf("raw = %+v", raw)
			}
			stored, ok := p.store.get(id)
			if !ok || stored.Type != 3 || stored.LocalType != "3" || stored.ServerID == nil ||
				*stored.ServerID != "999" || stored.Peer == nil || *stored.Peer != "alice" ||
				stored.Outgoing == nil || !*stored.Outgoing {
				t.Fatalf("stored = %+v", stored)
			}
		})
	}
}

func TestMessageSendFileClassifiesByContent(t *testing.T) {
	runtime := &fakeRuntime{imageResult: driver.ImageSendReceipt{
		AppSendReceipt: driver.AppSendReceipt{
			Accepted:        true,
			ServerMessageID: syncString("1"),
			ClientIDMatches: true,
		},
		Content: "<msg><img/></msg>",
	}}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	if _, err := p.MessageSendFile("alice", fileTestBox(t, "report.txt", testImagePayload(t, "jpeg", 20, 10))); err != nil {
		t.Fatal(err)
	}
	if runtime.imageCalls != 1 || runtime.fileCalls != 0 {
		t.Fatalf("image dispatch = %d, %d", runtime.imageCalls, runtime.fileCalls)
	}

	runtime = &fakeRuntime{fileResult: driver.FileSendReceipt{
		AppSendReceipt: driver.AppSendReceipt{
			Accepted:        true,
			ServerMessageID: syncString("2"),
			ClientIDMatches: true,
		},
		Content: "<appmsg/>",
	}}
	p, err = newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	if _, err := p.MessageSendFile("alice", fileTestBox(t, "photo.jpg", []byte("plain text"))); err != nil {
		t.Fatal(err)
	}
	if runtime.fileCalls != 1 || runtime.imageCalls != 0 {
		t.Fatalf("file dispatch = %d, %d", runtime.fileCalls, runtime.imageCalls)
	}
}

func TestMessageSendImageOutcomes(t *testing.T) {
	accepted := driver.AppSendReceipt{
		Accepted:        true,
		ServerMessageID: syncString("1"),
		ClientIDMatches: true,
	}
	cases := []struct {
		name      string
		result    driver.ImageSendReceipt
		err       error
		want      error
		uncertain bool
	}{
		{"rejected", driver.ImageSendReceipt{AppSendReceipt: driver.AppSendReceipt{ServiceCode: 7}}, nil, nil, false},
		{"uncorrelated", driver.ImageSendReceipt{AppSendReceipt: driver.AppSendReceipt{Accepted: true, ServerMessageID: syncString("1")}, Content: "<msg><img/></msg>"}, nil, ErrSendUncertain, true},
		{"missing server ID", driver.ImageSendReceipt{AppSendReceipt: driver.AppSendReceipt{Accepted: true, ClientIDMatches: true}, Content: "<msg><img/></msg>"}, nil, ErrSendUncertain, true},
		{"missing content", driver.ImageSendReceipt{AppSendReceipt: accepted}, nil, ErrSendUncertain, true},
		{"unwrapped content", driver.ImageSendReceipt{AppSendReceipt: accepted, Content: "<img/>"}, nil, ErrSendUncertain, true},
		{"transport", driver.ImageSendReceipt{}, errors.New("transport"), ErrSendUncertain, true},
		{"session stopped", driver.ImageSendReceipt{}, driver.ErrSessionStopped, driver.ErrSessionStopped, false},
		{"media upload", driver.ImageSendReceipt{}, fmt.Errorf("synthetic image failure: %w", driver.ErrMediaUpload), ErrMediaUpload, false},
		{"service rejection", driver.ImageSendReceipt{}, &driver.ServiceRejected{Service: "uploadmsgimg", Code: 5}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{imageResult: c.result, imageErr: c.err}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			_, err = p.MessageSendFile("alice", fileTestBox(t, "photo.jpg", testImagePayload(t, "jpeg", 20, 10)))
			if err == nil {
				t.Fatal("send accepted")
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
			if errors.Is(err, ErrSendUncertain) != c.uncertain {
				t.Fatalf("uncertain = %t, error = %v", c.uncertain, err)
			}
			if c.name == "media upload" && !strings.Contains(err.Error(), "synthetic image failure") {
				t.Fatalf("upload cause lost: %v", err)
			}
			if c.name == "rejected" || c.name == "service rejection" {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) || rejected.Service != "uploadmsgimg" {
					t.Fatalf("service rejection = %v", err)
				}
			}
			if runtime.imageCalls != 1 || runtime.fileCalls != 0 {
				t.Fatalf("image/file calls = %d, %d", runtime.imageCalls, runtime.fileCalls)
			}
			if len(p.store.list()) != 0 {
				t.Fatal("failed send was stored")
			}
		})
	}
}

func TestMessageSendFileOutcomes(t *testing.T) {
	accepted := driver.AppSendReceipt{
		Accepted:        true,
		ServerMessageID: syncString("1"),
		ClientIDMatches: true,
	}
	cases := []struct {
		name      string
		result    driver.FileSendReceipt
		err       error
		want      error
		uncertain bool
	}{
		{"rejected", driver.FileSendReceipt{AppSendReceipt: driver.AppSendReceipt{ServiceCode: 7}}, nil, nil, false},
		{"uncorrelated", driver.FileSendReceipt{AppSendReceipt: driver.AppSendReceipt{Accepted: true, ServerMessageID: syncString("1")}, Content: "<appmsg/>"}, nil, ErrSendUncertain, true},
		{"missing server ID", driver.FileSendReceipt{AppSendReceipt: driver.AppSendReceipt{Accepted: true, ClientIDMatches: true}, Content: "<appmsg/>"}, nil, ErrSendUncertain, true},
		{"missing content", driver.FileSendReceipt{AppSendReceipt: accepted}, nil, ErrSendUncertain, true},
		{"oversized content", driver.FileSendReceipt{AppSendReceipt: accepted, Content: strings.Repeat("a", maxFileStoredXMLBytes+1)}, nil, ErrSendUncertain, true},
		{"transport", driver.FileSendReceipt{}, errors.New("transport"), ErrSendUncertain, true},
		{"session stopped", driver.FileSendReceipt{}, driver.ErrSessionStopped, driver.ErrSessionStopped, false},
		{"media upload", driver.FileSendReceipt{}, fmt.Errorf("synthetic CDN failure: %w", driver.ErrMediaUpload), ErrMediaUpload, false},
		{"service rejection", driver.FileSendReceipt{}, &driver.ServiceRejected{Service: "cdndns", Code: 5}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{fileResult: c.result, fileErr: c.err}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			_, err = p.MessageSendFile("alice", fileTestBox(t, "report.txt", []byte("data")))
			if err == nil {
				t.Fatal("send accepted")
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
			if errors.Is(err, ErrSendUncertain) != c.uncertain {
				t.Fatalf("uncertain = %t, error = %v", c.uncertain, err)
			}
			if c.name == "media upload" && !strings.Contains(err.Error(), "synthetic CDN failure") {
				t.Fatalf("upload cause lost: %v", err)
			}
			if c.name == "rejected" || c.name == "service rejection" {
				var rejected *driver.ServiceRejected
				if !errors.As(err, &rejected) {
					t.Fatalf("service rejection = %v", err)
				}
			}
			if runtime.fileCalls != 1 {
				t.Fatalf("file calls = %d", runtime.fileCalls)
			}
			if len(p.store.list()) != 0 {
				t.Fatal("failed send was stored")
			}
		})
	}
}
