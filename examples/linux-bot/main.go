package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"log"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wechaty/go-wechaty/wechaty"
	puppetlinux "github.com/wechaty/go-wechaty/wechaty-puppet-linux"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"
	"github.com/wechaty/go-wechaty/wechaty/user"
)

func main() {
	var (
		stateDir     string
		qrPath       string
		computerName string
		freshLogin   bool
	)
	flag.StringVar(&stateDir, "state", filepath.Join(".state", "wechaty-linux"), "private directory (0700) for encrypted session persistence")
	flag.StringVar(&qrPath, "qr", "", "private QR PNG output path (default <state>/qr.png)")
	flag.StringVar(&computerName, "computer", "go-wechaty-linux", "computer name shown during phone login approval")
	flag.BoolVar(&freshLogin, "fresh", false, "ignore any saved ticket and force QR login")
	flag.Parse()

	absState, err := filepath.Abs(stateDir)
	if err != nil {
		log.Fatalf("resolve state dir: %v", err)
	}
	if err := os.MkdirAll(absState, 0o700); err != nil {
		log.Fatalf("create state dir: %v", err)
	}
	if qrPath == "" {
		qrPath = filepath.Join(absState, "qr.png")
	}

	p, err := puppetlinux.NewPuppetLinux(puppetlinux.Options{
		StateDir:     absState,
		ComputerName: computerName,
		FreshLogin:   freshLogin,
		OnRecoveryEvent: func(ev puppetlinux.RecoveryEvent) {
			if ev.Err != nil {
				log.Printf("recovery [%s]: %s (%v)", ev.Stage, ev.Message, ev.Err)
				return
			}
			log.Printf("recovery [%s]: %s", ev.Stage, ev.Message)
		},
	})
	if err != nil {
		log.Fatalf("init puppet: %v", err)
	}
	defer func() { _ = p.Close() }()

	bot := wechaty.NewWechaty(
		wechaty.WithPuppet(p),
		wechaty.WithName(filepath.Join(absState, "memory-card")),
	)

	bot.OnScan(func(_ *wechaty.Context, qrCode string, status schemas.ScanStatus, _ string) {
		if status != schemas.ScanStatusWaiting {
			log.Printf("scan status: %s", status)
			return
		}
		pngBytes, err := decodeQRDataURI(qrCode)
		if err != nil {
			log.Printf("decode QR image failed: %v", err)
			return
		}
		if err := writePrivateQR(qrPath, pngBytes); err != nil {
			log.Printf("save QR PNG failed: %v", err)
		} else {
			fmt.Printf("Saved QR code image to %s\n", qrPath)
		}
		if err := renderTerminalQR(os.Stdout, pngBytes); err != nil {
			log.Printf("render terminal QR failed: %v", err)
		}
	})

	bot.OnLogin(func(_ *wechaty.Context, self *user.ContactSelf) {
		log.Printf("logged in as %s (method=%s)", self.ID(), p.RecoveryMethod())
	})

	bot.OnLogout(func(_ *wechaty.Context, self *user.ContactSelf, reason string) {
		log.Printf("logged out %s: %s", self.ID(), reason)
	})

	bot.OnError(func(_ *wechaty.Context, err error) {
		log.Printf("bot error: %v", err)
	})

	bot.OnMessage(func(_ *wechaty.Context, msg *user.Message) {
		if msg.Self() || msg.Age() > 2*time.Minute {
			return
		}
		if msg.Type() == schemas.MessageTypeText && msg.Text() == "#ding" {
			if _, err := msg.Say("dong"); err != nil {
				log.Printf("reply error: %v", err)
			}
		}
	})

	if err := bot.Start(); err != nil {
		log.Fatalf("start bot: %v", err)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh
}

func decodeQRDataURI(uri string) ([]byte, error) {
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(uri, prefix) {
		return nil, errors.New("scan event did not carry a PNG data URI")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, prefix))
	if err != nil {
		return nil, fmt.Errorf("decode QR PNG: %w", err)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(raw)); err != nil {
		return nil, fmt.Errorf("validate QR PNG: %w", err)
	}
	return raw, nil
}

func writePrivateQR(path string, data []byte) error {
	info, err := os.Lstat(path)
	if err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return errors.New("unsafe QR path")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func renderTerminalQR(w io.Writer, pngBytes []byte) error {
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return err
	}
	b := img.Bounds()
	gray := image.NewGray(b)
	draw.Draw(gray, b, image.White, image.Point{}, draw.Src)
	draw.Draw(gray, b, img, b.Min, draw.Over)

	bbox, ok := darkBounds(gray)
	if !ok {
		return errors.New("QR image has no dark modules")
	}
	dim, err := detectQRDimension(gray, bbox)
	if err != nil {
		return err
	}
	const quietZone = 2
	size := dim + 2*quietZone
	for y := 0; y < size; y += 2 {
		var line strings.Builder
		for x := 0; x < size; x++ {
			top := qrBlack(gray, bbox, dim, x-quietZone, y-quietZone)
			bottom := y+1 < size && qrBlack(gray, bbox, dim, x-quietZone, y+1-quietZone)
			switch {
			case top && bottom:
				line.WriteString("█")
			case top:
				line.WriteString("▀")
			case bottom:
				line.WriteString("▄")
			default:
				line.WriteString(" ")
			}
		}
		if _, err := fmt.Fprintln(w, line.String()); err != nil {
			return err
		}
	}
	return nil
}

func darkBounds(gray *image.Gray) (image.Rectangle, bool) {
	b := gray.Bounds()
	minX, minY := b.Max.X, b.Max.Y
	maxX, maxY := b.Min.X-1, b.Min.Y-1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if gray.GrayAt(x, y).Y >= 128 {
				continue
			}
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	if maxX < minX || maxY < minY {
		return image.Rectangle{}, false
	}
	return image.Rect(minX, minY, maxX+1, maxY+1), true
}

func detectQRDimension(gray *image.Gray, bbox image.Rectangle) (int, error) {
	w, h := float64(bbox.Dx()), float64(bbox.Dy())
	bestDim := 0
	bestErr := math.Inf(1)
	for dim := 21; dim <= 177; dim += 4 {
		mw, mh := w/float64(dim), h/float64(dim)
		if mw < 1 || mh < 1 || math.Abs(mw-mh) > math.Max(1, 0.1*math.Min(mw, mh)) {
			continue
		}
		if !finderOK(gray, bbox, dim, 0, 0) ||
			!finderOK(gray, bbox, dim, dim-7, 0) ||
			!finderOK(gray, bbox, dim, 0, dim-7) {
			continue
		}
		score := math.Abs(mw-math.Round(mw)) + math.Abs(mh-math.Round(mh))
		if score < bestErr {
			bestErr = score
			bestDim = dim
		}
	}
	if bestDim != 0 {
		return bestDim, nil
	}
	return 0, errors.New("could not detect QR module grid")
}

func finderOK(gray *image.Gray, bbox image.Rectangle, dim, ox, oy int) bool {
	for y := 0; y < 7; y++ {
		for x := 0; x < 7; x++ {
			want := x == 0 || x == 6 || y == 0 || y == 6 || (x >= 2 && x <= 4 && y >= 2 && y <= 4)
			if qrBlack(gray, bbox, dim, ox+x, oy+y) != want {
				return false
			}
		}
	}
	return true
}

func qrBlack(gray *image.Gray, bbox image.Rectangle, dim, x, y int) bool {
	if x < 0 || y < 0 || x >= dim || y >= dim {
		return false
	}
	cx := float64(bbox.Min.X) + (float64(x)+0.5)*float64(bbox.Dx())/float64(dim)
	cy := float64(bbox.Min.Y) + (float64(y)+0.5)*float64(bbox.Dy())/float64(dim)
	return gray.GrayAt(int(cx), int(cy)).Y < 128
}
