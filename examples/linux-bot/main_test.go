package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qrgen "github.com/skip2/go-qrcode"
)

func TestDecodeQRDataURI(t *testing.T) {
	qrPNG, err := qrgen.Encode("https://weixin.qq.com/x/test-login", qrgen.Medium, 256)
	if err != nil {
		t.Fatalf("qrgen.Encode: %v", err)
	}

	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(qrPNG)
	got, err := decodeQRDataURI(uri)
	if err != nil {
		t.Fatalf("decodeQRDataURI(valid) error = %v", err)
	}
	if !bytes.Equal(got, qrPNG) {
		t.Fatalf("decodeQRDataURI bytes len = %d, want %d", len(got), len(qrPNG))
	}

	cases := []struct {
		name string
		uri  string
	}{
		{name: "wrong prefix", uri: "https://example.com/qr.png"},
		{name: "invalid base64", uri: "data:image/png;base64,%%%invalid%%%"},
		{name: "non-PNG payload", uri: "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not-a-png"))},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeQRDataURI(tc.uri); err == nil {
				t.Fatalf("decodeQRDataURI(%s) error = nil, want error", tc.name)
			}
		})
	}
}

func TestWritePrivateQR(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "qr.png")
	first := []byte("first-qr-png")
	if err := writePrivateQR(target, first); err != nil {
		t.Fatalf("writePrivateQR(first) error = %v", err)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatalf("os.Lstat(target) error = %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("permissions = %v, want 0600", info.Mode().Perm())
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, first) {
		t.Fatalf("read back = (%q, %v), want %q", got, err, first)
	}

	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatalf("os.Chmod: %v", err)
	}
	second := []byte("second-qr-png")
	if err := writePrivateQR(target, second); err != nil {
		t.Fatalf("writePrivateQR(overwrite) error = %v", err)
	}
	info, err = os.Lstat(target)
	if err != nil {
		t.Fatalf("os.Lstat(overwrite) error = %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("overwrite permissions = %v, want 0600", info.Mode().Perm())
	}
	got, err = os.ReadFile(target)
	if err != nil || !bytes.Equal(got, second) {
		t.Fatalf("overwrite read back = (%q, %v), want %q", got, err, second)
	}

	link := filepath.Join(dir, "link.png")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	if err := writePrivateQR(link, first); err == nil || !strings.Contains(err.Error(), "unsafe QR path") {
		t.Fatalf("writePrivateQR(symlink) = %v, want unsafe QR path", err)
	}

	if err := writePrivateQR(dir, first); err == nil || !strings.Contains(err.Error(), "unsafe QR path") {
		t.Fatalf("writePrivateQR(dir) = %v, want unsafe QR path", err)
	}
}

func TestRenderTerminalQR(t *testing.T) {
	payloads := []struct {
		name string
		data string
	}{
		{name: "short", data: "https://weixin.qq.com/x/abc"},
		{name: "long", data: "https://weixin.qq.com/x/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
	}
	for _, tc := range payloads {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			qrPNG, err := qrgen.Encode(tc.data, qrgen.Medium, 256)
			if err != nil {
				t.Fatalf("qrgen.Encode(%s): %v", tc.name, err)
			}
			var buf bytes.Buffer
			if err := renderTerminalQR(&buf, qrPNG); err != nil {
				t.Fatalf("renderTerminalQR(%s) error = %v", tc.name, err)
			}
			out := buf.String()
			if len(out) == 0 || !strings.Contains(out, "█") {
				t.Fatalf("renderTerminalQR(%s) output missing block runes: %q", tc.name, out)
			}
		})
	}

	var buf bytes.Buffer
	if err := renderTerminalQR(&buf, []byte("not-a-png")); err == nil {
		t.Fatal("renderTerminalQR(invalid PNG) error = nil, want error")
	}

	whiteImg := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(whiteImg, whiteImg.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	var whitePNG bytes.Buffer
	if err := png.Encode(&whitePNG, whiteImg); err != nil {
		t.Fatalf("png.Encode(white): %v", err)
	}
	if err := renderTerminalQR(&buf, whitePNG.Bytes()); err == nil || !strings.Contains(err.Error(), "QR image has no dark modules") {
		t.Fatalf("renderTerminalQR(all-white) = %v, want QR image has no dark modules", err)
	}
}
