package client

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/media"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/mmtls"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

func testAccountState(t *testing.T) *AccountState {
	t.Helper()
	device, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	return &AccountState{
		Schema:      1,
		Device:      *device,
		UIN:         12345,
		OwnUsername: "wxid_synthetic",
		Cookie:      []byte{1},
		SessionKey:  bytes.Repeat([]byte{0x11}, 16),
		RequestKey:  bytes.Repeat([]byte{0x22}, 24),
		ResponseKey: bytes.Repeat([]byte{0x33}, 24),
		LongHost:    "long.weixin.qq.com",
		ShortHost:   "short.weixin.qq.com",
	}
}

func textSendResponse(t *testing.T, destination string, clientID uint32, outerCode, itemCode int32, serverID uint64) []byte {
	t.Helper()
	itemParts := [][]byte{
		protobuf.Uint(1, uint64(uint32(itemCode))),
		protobuf.Bytes(2, message(t, protobuf.Bytes(1, []byte(destination)))),
		protobuf.Uint(3, 0),
		protobuf.Uint(4, uint64(clientID)),
		protobuf.Uint(5, 0),
		protobuf.Uint(6, 0),
		protobuf.Uint(7, 0),
	}
	if itemCode == 0 {
		itemParts = append(itemParts, protobuf.Uint(8, serverID))
	}
	return message(t,
		protobuf.Bytes(1, baseResponse(outerCode)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, message(t, itemParts...)),
	)
}

func TestAccountClientSendText(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	clientID := wire.ClientMessageID([]byte("task-1"))
	client.rpc = func(_ context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
		if cgi != 522 || path != "/cgi-bin/micromsg-bin/newsendmsg" {
			t.Fatalf("route = %d %s", cgi, path)
		}
		fields, err := protobuf.Decode(request)
		if err != nil {
			t.Fatal(err)
		}
		itemRaw, err := protobuf.Data(fields, 2)
		if err != nil {
			t.Fatal(err)
		}
		item, err := protobuf.Decode(itemRaw)
		if err != nil {
			t.Fatal(err)
		}
		if content, _ := protobuf.Data(item, 2); string(content) != "hello" {
			t.Fatalf("content = %q", content)
		}
		return textSendResponse(t, "alice", clientID, 0, 0, 777), nil
	}
	result, err := client.SendText(context.Background(), "alice", "hello", SendTextOptions{IdempotencyKey: "task-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Accepted || result.ServerMessageID == nil || *result.ServerMessageID != "777" ||
		!result.ReturnedDestinationMatches || !result.ReturnedClientIDMatches {
		t.Fatalf("result = %+v", result)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return message(t, protobuf.Bytes(1, baseResponse(7))), nil
	}
	rejected, err := client.SendText(context.Background(), "alice", "hello", SendTextOptions{IdempotencyKey: "task-2"})
	if err != nil || rejected.Accepted || rejected.OuterCode != 7 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return nil, errors.New("synthetic transport failure")
	}
	if _, err := client.SendText(context.Background(), "alice", "hello", SendTextOptions{IdempotencyKey: "task-3"}); err == nil {
		t.Fatal("transport failure accepted")
	}
	if _, err := client.SendText(context.Background(), "alice", "hello", SendTextOptions{}); err == nil {
		t.Fatal("missing idempotency key accepted")
	}
}

func TestAccountClientSendApp(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	calls := 0
	client.rpc = func(_ context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
		calls++
		if cgi != 222 || path != "/cgi-bin/micromsg-bin/sendappmsg" {
			t.Fatalf("route = %d %s", cgi, path)
		}
		fields, err := protobuf.Decode(request)
		if err != nil {
			t.Fatal(err)
		}
		appRaw, err := protobuf.Data(fields, 2)
		if err != nil {
			t.Fatal(err)
		}
		app, err := protobuf.Decode(appRaw)
		if err != nil {
			t.Fatal(err)
		}
		if own, _ := protobuf.Data(app, 1); string(own) != "wxid_synthetic" {
			t.Fatalf("own = %q", own)
		}
		if destination, _ := protobuf.Data(app, 4); string(destination) != "alice" {
			t.Fatalf("destination = %q", destination)
		}
		if appType, _ := protobuf.Scalar(app, 5); appType != 5 {
			t.Fatalf("type = %d", appType)
		}
		if content, _ := protobuf.Data(app, 6); string(content) != "<appmsg/>" {
			t.Fatalf("content = %q", content)
		}
		if created, _ := protobuf.Scalar(app, 7); created == 0 {
			t.Fatal("missing created timestamp")
		}
		if clientID, _ := protobuf.Data(app, 8); string(clientID) != "share-key" {
			t.Fatalf("client ID = %q", clientID)
		}
		return message(t,
			protobuf.Bytes(1, baseResponse(0)),
			protobuf.Uint(5, 1),
			protobuf.Uint(7, 2),
			protobuf.Uint(9, 999),
			protobuf.Bytes(6, []byte("share-key")),
		), nil
	}
	result, err := client.SendApp(context.Background(), "alice", "<appmsg/>", SendAppOptions{IdempotencyKey: "share-key"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Accepted || result.ServerMessageID == nil || *result.ServerMessageID != "999" ||
		!result.ClientIDMatches {
		t.Fatalf("result = %+v", result)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		calls++
		return message(t, protobuf.Bytes(1, baseResponse(7))), nil
	}
	rejected, err := client.SendApp(context.Background(), "alice", "<appmsg/>", SendAppOptions{IdempotencyKey: "share-key"})
	if err != nil || rejected.Accepted || rejected.ServiceCode != 7 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		t.Fatal("invalid request reached the transport")
		return nil, nil
	}
	if _, err := client.SendApp(context.Background(), "alice", "", SendAppOptions{IdempotencyKey: "share-key"}); err == nil {
		t.Fatal("empty content accepted")
	}
	if _, err := client.SendApp(context.Background(), "alice", "<appmsg/>", SendAppOptions{}); err == nil {
		t.Fatal("missing idempotency key accepted")
	}
	if calls != 2 {
		t.Fatalf("transport calls = %d", calls)
	}

	client.Zero()
	if _, err := client.SendApp(context.Background(), "alice", "<appmsg/>", SendAppOptions{IdempotencyKey: "share-key"}); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped send = %v", err)
	}
}

type fakeMediaUploader struct {
	calls    int
	prepared *media.PreparedUpload
	result   media.UploadedFile
	err      error
	onUpload func(*media.PreparedUpload)

	imageCalls    int
	imagePrepared *media.PreparedImage
	imageResult   media.UploadedImage
	imageErr      error
	onUploadImage func(*media.PreparedImage)
}

func (f *fakeMediaUploader) Upload(_ context.Context, prepared *media.PreparedUpload) (media.UploadedFile, error) {
	f.calls++
	f.prepared = prepared
	if f.onUpload != nil {
		f.onUpload(prepared)
	}
	return f.result, f.err
}

func (f *fakeMediaUploader) UploadImage(_ context.Context, prepared *media.PreparedImage) (media.UploadedImage, error) {
	f.imageCalls++
	f.imagePrepared = prepared
	if f.onUploadImage != nil {
		f.onUploadImage(prepared)
	}
	return f.imageResult, f.imageErr
}

func TestAccountClientSendFile(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	data := []byte("hello file")
	sum := md5.Sum(data)
	wantMD5 := hex.EncodeToString(sum[:])
	cdnReply := func(t *testing.T) []byte {
		group := message(t,
			protobuf.Uint(1, 7),
			protobuf.Uint(2, 12345),
			protobuf.Bytes(8, protobuf.Buffer([]byte("auth-key"))),
			protobuf.Bytes(6, message(t, protobuf.Bytes(1, []byte("1.2.3.4")))),
		)
		return message(t, protobuf.Bytes(1, baseResponse(0)), protobuf.Bytes(2, group))
	}
	sendAccepted := func(clientID string) []byte {
		return message(t,
			protobuf.Bytes(1, baseResponse(0)),
			protobuf.Uint(5, 1),
			protobuf.Uint(7, 2),
			protobuf.Uint(9, 999),
			protobuf.Bytes(6, []byte(clientID)),
		)
	}
	uploader := &fakeMediaUploader{result: media.UploadedFile{FileID: "cdn-file", MD5: wantMD5}}
	factoryCalls := 0
	client.mediaFactory = func(config wire.CDNConfig, timeout time.Duration) (mediaUploader, error) {
		factoryCalls++
		if config.Version != 7 || config.UIN != 12345 || string(config.AuthKey) != "auth-key" ||
			len(config.ServerIPs) != 1 || config.ServerIPs[0] != "1.2.3.4" ||
			config.ClientOSType != state.Device.DeviceType || timeout != 20*time.Second {
			t.Fatalf("cdn config = %+v, timeout = %v", config, timeout)
		}
		return uploader, nil
	}
	sendCalls := 0
	client.rpc = func(_ context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
		switch cgi {
		case 379:
			if path != "/cgi-bin/micromsg-bin/getcdndns" {
				t.Fatalf("CDN path = %q", path)
			}
			return cdnReply(t), nil
		case 222:
			sendCalls++
			if path != "/cgi-bin/micromsg-bin/sendappmsg" {
				t.Fatalf("send path = %q", path)
			}
			fields, err := protobuf.Decode(request)
			if err != nil {
				t.Fatal(err)
			}
			if digest, _ := protobuf.Data(fields, 5); string(digest) != wantMD5 {
				t.Fatalf("outer MD5 = %q", digest)
			}
			appRaw, err := protobuf.Data(fields, 2)
			if err != nil {
				t.Fatal(err)
			}
			app, err := protobuf.Decode(appRaw)
			if err != nil {
				t.Fatal(err)
			}
			if destination, _ := protobuf.Data(app, 4); string(destination) != "alice" {
				t.Fatalf("destination = %q", destination)
			}
			if appType, _ := protobuf.Scalar(app, 5); appType != 6 {
				t.Fatalf("app type = %d", appType)
			}
			content, _ := protobuf.Data(app, 6)
			text := string(content)
			for _, want := range []string{
				"<title>report.txt</title>", "<type>6</type>",
				"<cdnattachurl>cdn-file</cdnattachurl>", "<md5>" + wantMD5 + "</md5>",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("content missing %q: %s", want, text)
				}
			}
			if created, _ := protobuf.Scalar(app, 7); created == 0 {
				t.Fatal("missing created timestamp")
			}
			if clientID, _ := protobuf.Data(app, 8); string(clientID) != "file-key" {
				t.Fatalf("client ID = %q", clientID)
			}
			return sendAccepted("file-key"), nil
		default:
			t.Fatalf("unexpected CGI %d", cgi)
			return nil, nil
		}
	}
	result, err := client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Accepted || result.ServerMessageID == nil || *result.ServerMessageID != "999" ||
		!result.ClientIDMatches || !strings.Contains(result.Content, "<type>6</type>") ||
		!strings.Contains(result.Content, "<cdnattachurl>cdn-file</cdnattachurl>") {
		t.Fatalf("result = %+v", result)
	}
	if factoryCalls != 1 || sendCalls != 1 || uploader.calls != 1 {
		t.Fatalf("calls = %d, %d, %d", factoryCalls, sendCalls, uploader.calls)
	}
	if uploader.prepared == nil || uploader.prepared.Kind != media.MediaFile ||
		uploader.prepared.FileName != "report.txt" || uploader.prepared.Destination != "alice" ||
		uploader.prepared.PlaintextBytes != uint32(len(data)) || uploader.prepared.MD5 != wantMD5 {
		t.Fatalf("prepared = %+v", uploader.prepared)
	}
	if bytes.Equal(uploader.prepared.Encrypted, data) {
		t.Fatal("file was not encrypted")
	}

	uploader = &fakeMediaUploader{err: errors.New("synthetic upload failure")}
	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	_, err = client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"})
	if !errors.Is(err, ErrMediaUpload) || !strings.Contains(err.Error(), "synthetic upload failure") {
		t.Fatalf("upload failure = %v", err)
	}
	if sendCalls != 1 {
		t.Fatalf("failed upload was submitted: %d", sendCalls)
	}

	uploader = &fakeMediaUploader{err: &media.ServiceRejected{Code: 7}}
	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	_, err = client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"})
	var cdnRejected *ServiceRejected
	if !errors.As(err, &cdnRejected) || cdnRejected.Service != "cdn" || cdnRejected.Code != 7 ||
		errors.Is(err, ErrMediaUpload) {
		t.Fatalf("upload rejection = %v", err)
	}

	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) {
		return nil, errors.New("synthetic factory failure")
	}
	if _, err := client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"}); !errors.Is(err, ErrMediaUpload) {
		t.Fatalf("factory failure = %v", err)
	}

	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) {
		t.Fatal("CDN rejection reached the uploader")
		return nil, nil
	}
	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return message(t, protobuf.Bytes(1, baseResponse(7))), nil
	}
	_, err = client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"})
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 7 || errors.Is(err, ErrMediaUpload) {
		t.Fatalf("CDN rejection = %v", err)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return nil, errors.New("synthetic CDN transport failure")
	}
	if _, err := client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"}); !errors.Is(err, ErrMediaUpload) {
		t.Fatalf("CDN transport failure = %v", err)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		t.Fatal("invalid request reached the transport")
		return nil, nil
	}
	if _, err := client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{}); err == nil {
		t.Fatal("missing idempotency key accepted")
	}
	if _, err := client.SendFile(context.Background(), "alice", "", data, SendAppOptions{IdempotencyKey: "file-key"}); !errors.Is(err, ErrMediaUpload) {
		t.Fatalf("empty filename = %v", err)
	}
	if _, err := client.SendFile(context.Background(), "alice", "report.txt", nil, SendAppOptions{IdempotencyKey: "file-key"}); !errors.Is(err, ErrMediaUpload) {
		t.Fatalf("empty data = %v", err)
	}
	if _, err := client.SendFile(context.Background(), "bad id", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"}); !errors.Is(err, ErrMediaUpload) {
		t.Fatalf("invalid destination = %v", err)
	}

	uploader = &fakeMediaUploader{result: media.UploadedFile{FileID: "cdn-file", MD5: wantMD5}}
	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	postSubmission := func(t *testing.T, reply func() ([]byte, error)) {
		t.Helper()
		client.rpc = func(_ context.Context, cgi uint16, _ string, _ []byte) ([]byte, error) {
			switch cgi {
			case 379:
				return cdnReply(t), nil
			case 222:
				return reply()
			default:
				t.Fatalf("unexpected CGI %d", cgi)
				return nil, nil
			}
		}
	}
	postSubmission(t, func() ([]byte, error) {
		return nil, errors.New("synthetic send transport failure")
	})
	_, err = client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"})
	var sendRejected *ServiceRejected
	if err == nil || errors.Is(err, ErrMediaUpload) || errors.As(err, &sendRejected) {
		t.Fatalf("send transport failure = %v", err)
	}
	postSubmission(t, func() ([]byte, error) {
		return message(t, protobuf.Bytes(1, baseResponse(0))), nil
	})
	_, err = client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"})
	if err == nil || errors.Is(err, ErrMediaUpload) || errors.As(err, &sendRejected) {
		t.Fatalf("malformed send reply = %v", err)
	}

	uploader = &fakeMediaUploader{
		result:   media.UploadedFile{FileID: "cdn-file", MD5: wantMD5},
		onUpload: func(*media.PreparedUpload) { client.Zero() },
	}
	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	client.rpc = func(_ context.Context, cgi uint16, _ string, _ []byte) ([]byte, error) {
		if cgi != 379 {
			t.Fatalf("stopped send reached CGI %d", cgi)
		}
		return cdnReply(t), nil
	}
	if _, err := client.SendFile(context.Background(), "alice", "report.txt", data, SendAppOptions{IdempotencyKey: "file-key"}); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped during upload = %v", err)
	}
}

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestAccountClientSendImage(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	data := testJPEG(t, 200, 120)
	cdnReply := func(t *testing.T) []byte {
		group := message(t,
			protobuf.Uint(1, 7),
			protobuf.Uint(2, 12345),
			protobuf.Bytes(8, protobuf.Buffer([]byte("auth-key"))),
			protobuf.Bytes(6, message(t, protobuf.Bytes(1, []byte("1.2.3.4")))),
		)
		return message(t, protobuf.Bytes(1, baseResponse(0)), protobuf.Bytes(2, group))
	}
	imageAccepted := func() []byte {
		return message(t,
			protobuf.Bytes(1, baseResponse(0)),
			protobuf.Uint(2, 0),
			protobuf.Uint(6, 0),
			protobuf.Uint(7, 0),
			protobuf.Uint(8, 0),
			protobuf.Uint(9, 0),
			protobuf.Bytes(3, message(t, protobuf.Bytes(1, []byte("image-key")))),
			protobuf.Bytes(4, message(t, protobuf.Bytes(1, []byte("wxid_synthetic")))),
			protobuf.Bytes(5, message(t, protobuf.Bytes(1, []byte("alice")))),
			protobuf.Uint(10, 999),
		)
	}
	uploader := &fakeMediaUploader{}
	uploader.onUploadImage = func(prepared *media.PreparedImage) {
		uploader.imageResult = media.UploadedImage{
			FileID:          "image-file",
			StandardMD5:     prepared.Standard.MD5,
			StandardBytes:   prepared.Standard.PlaintextBytes,
			ThumbnailBytes:  prepared.Thumbnail.PlaintextBytes,
			ThumbnailWidth:  prepared.Thumbnail.Width,
			ThumbnailHeight: prepared.Thumbnail.Height,
		}
	}
	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	sendCalls := 0
	client.rpc = func(_ context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
		switch cgi {
		case 379:
			return cdnReply(t), nil
		case 110:
			sendCalls++
			if path != "/cgi-bin/micromsg-bin/uploadmsgimg" {
				t.Fatalf("path = %q", path)
			}
			prepared := uploader.imagePrepared
			if prepared == nil {
				t.Fatal("image was not uploaded")
			}
			fields, err := protobuf.Decode(request)
			if err != nil {
				t.Fatal(err)
			}
			for number, want := range map[uint32]string{
				2: "image-key", 3: "wxid_synthetic", 4: "alice",
			} {
				raw, err := protobuf.Data(fields, number)
				if err != nil {
					t.Fatal(err)
				}
				item, err := protobuf.Decode(raw)
				if err != nil {
					t.Fatal(err)
				}
				value, err := protobuf.Data(item, 1)
				if err != nil || string(value) != want {
					t.Fatalf("field %d = %q, %v", number, value, err)
				}
			}
			for number, want := range map[uint32]uint64{
				5: uint64(prepared.Thumbnail.PlaintextBytes),
				6: 0, 7: uint64(prepared.Thumbnail.PlaintextBytes), 9: 3,
				11: 0, 12: 2, 13: 0, 18: 1, 19: 0,
				20: uint64(prepared.Standard.PlaintextBytes),
				22: uint64(prepared.Thumbnail.PlaintextBytes),
				23: uint64(prepared.Thumbnail.Height),
				24: uint64(prepared.Thumbnail.Width),
			} {
				value, err := protobuf.Scalar(fields, number)
				if err != nil || value != want {
					t.Fatalf("field %d = %d, %v", number, value, err)
				}
			}
			key := hex.EncodeToString(prepared.Primary.AESKey)
			for number, want := range map[uint32]string{
				16: "image-file", 21: "image-file", 17: key, 25: key,
				27: prepared.Standard.MD5,
			} {
				value, err := protobuf.Data(fields, number)
				if err != nil || string(value) != want {
					t.Fatalf("field %d = %q, %v", number, value, err)
				}
			}
			return imageAccepted(), nil
		default:
			t.Fatalf("unexpected CGI %d", cgi)
			return nil, nil
		}
	}
	result, err := client.SendImage(context.Background(), "alice", "photo.jpg", data, SendAppOptions{IdempotencyKey: "image-key"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Accepted || result.ServerMessageID == nil || *result.ServerMessageID != "999" ||
		!result.ClientIDMatches || !strings.HasPrefix(result.Content, "<msg><img") ||
		!strings.Contains(result.Content, `cdnmidimgurl="image-file"`) {
		t.Fatalf("result = %+v", result)
	}
	if sendCalls != 1 || uploader.imageCalls != 1 {
		t.Fatalf("calls = %d, %d", sendCalls, uploader.imageCalls)
	}

	uploader = &fakeMediaUploader{imageErr: errors.New("synthetic image upload failure")}
	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	_, err = client.SendImage(context.Background(), "alice", "photo.jpg", data, SendAppOptions{IdempotencyKey: "image-key"})
	if !errors.Is(err, ErrMediaUpload) || !strings.Contains(err.Error(), "synthetic image upload failure") {
		t.Fatalf("upload failure = %v", err)
	}

	uploader = &fakeMediaUploader{imageErr: &media.ServiceRejected{Code: 9}}
	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	_, err = client.SendImage(context.Background(), "alice", "photo.jpg", data, SendAppOptions{IdempotencyKey: "image-key"})
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Service != "cdn" || rejected.Code != 9 {
		t.Fatalf("upload rejection = %v", err)
	}

	uploader = &fakeMediaUploader{}
	uploader.onUploadImage = func(prepared *media.PreparedImage) {
		uploader.imageResult = media.UploadedImage{
			FileID:          "image-file",
			StandardMD5:     prepared.Standard.MD5,
			StandardBytes:   prepared.Standard.PlaintextBytes,
			ThumbnailBytes:  prepared.Thumbnail.PlaintextBytes,
			ThumbnailWidth:  prepared.Thumbnail.Width,
			ThumbnailHeight: prepared.Thumbnail.Height,
		}
	}
	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	sendReply := func(t *testing.T, reply func() ([]byte, error)) {
		t.Helper()
		client.rpc = func(_ context.Context, cgi uint16, _ string, _ []byte) ([]byte, error) {
			switch cgi {
			case 379:
				return cdnReply(t), nil
			case 110:
				return reply()
			default:
				t.Fatalf("unexpected CGI %d", cgi)
				return nil, nil
			}
		}
	}
	sendReply(t, func() ([]byte, error) { return nil, errors.New("synthetic image send transport failure") })
	_, err = client.SendImage(context.Background(), "alice", "photo.jpg", data, SendAppOptions{IdempotencyKey: "image-key"})
	var sendRejected *ServiceRejected
	if err == nil || errors.Is(err, ErrMediaUpload) || errors.As(err, &sendRejected) {
		t.Fatalf("send transport failure = %v", err)
	}
	sendReply(t, func() ([]byte, error) {
		return message(t, protobuf.Bytes(1, baseResponse(0))), nil
	})
	_, err = client.SendImage(context.Background(), "alice", "photo.jpg", data, SendAppOptions{IdempotencyKey: "image-key"})
	if err == nil || errors.Is(err, ErrMediaUpload) || errors.As(err, &sendRejected) {
		t.Fatalf("malformed send reply = %v", err)
	}

	if _, err := client.SendImage(context.Background(), "alice", "photo.jpg", []byte("not an image"), SendAppOptions{IdempotencyKey: "image-key"}); !errors.Is(err, ErrMediaUpload) {
		t.Fatalf("invalid image = %v", err)
	}

	client.mediaFactory = func(wire.CDNConfig, time.Duration) (mediaUploader, error) { return uploader, nil }
	client.rpc = func(_ context.Context, cgi uint16, _ string, _ []byte) ([]byte, error) {
		if cgi != 379 {
			t.Fatalf("stopped image send reached CGI %d", cgi)
		}
		return cdnReply(t), nil
	}
	uploader.onUploadImage = func(prepared *media.PreparedImage) {
		uploader.imageResult = media.UploadedImage{
			FileID:          "image-file",
			StandardMD5:     prepared.Standard.MD5,
			StandardBytes:   prepared.Standard.PlaintextBytes,
			ThumbnailBytes:  prepared.Thumbnail.PlaintextBytes,
			ThumbnailWidth:  prepared.Thumbnail.Width,
			ThumbnailHeight: prepared.Thumbnail.Height,
		}
		client.Zero()
	}
	if _, err := client.SendImage(context.Background(), "alice", "photo.jpg", data, SendAppOptions{IdempotencyKey: "image-key"}); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped during upload = %v", err)
	}
}

func TestAccountClientRecall(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	client.rpc = func(_ context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
		if cgi != 594 || path != "/cgi-bin/micromsg-bin/revokemsg" {
			t.Fatalf("route = %d %s", cgi, path)
		}
		fields, err := protobuf.Decode(request)
		if err != nil {
			t.Fatal(err)
		}
		if clientID, _ := protobuf.Data(fields, 2); string(clientID) != "alice_1700000000_123" {
			t.Fatalf("client ID = %q", clientID)
		}
		if peer, _ := protobuf.Data(fields, 7); string(peer) != "alice" {
			t.Fatalf("peer = %q", peer)
		}
		if server, _ := protobuf.Scalar(fields, 9); server != 999 {
			t.Fatalf("server = %d", server)
		}
		return message(t, protobuf.Bytes(1, baseResponse(0))), nil
	}
	result, err := client.Recall(context.Background(), RecallOptions{
		PeerUsername:    "alice",
		ServerMessageID: "999",
		LocalID:         123,
		CreateTime:      1700000000,
	})
	if err != nil || !result.Accepted || result.ServiceCode != 0 {
		t.Fatalf("result = %+v, %v", result, err)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return message(t, protobuf.Bytes(1, baseResponse(-13))), nil
	}
	rejected, err := client.Recall(context.Background(), RecallOptions{
		PeerUsername: "alice", ServerMessageID: "999", LocalID: 123, CreateTime: 1700000000,
	})
	if err != nil || rejected.Accepted || rejected.ServiceCode != -13 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return nil, errors.New("synthetic transport failure")
	}
	if _, err := client.Recall(context.Background(), RecallOptions{
		PeerUsername: "alice", ServerMessageID: "999", LocalID: 123, CreateTime: 1700000000,
	}); err == nil {
		t.Fatal("transport failure accepted")
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		t.Fatal("invalid recall reached the transport")
		return nil, nil
	}
	if _, err := client.Recall(context.Background(), RecallOptions{
		PeerUsername: "alice", ServerMessageID: "01", LocalID: 123, CreateTime: 1700000000,
	}); err == nil {
		t.Fatal("invalid server ID accepted")
	}

	client.Zero()
	if _, err := client.Recall(context.Background(), RecallOptions{
		PeerUsername: "alice", ServerMessageID: "999", LocalID: 123, CreateTime: 1700000000,
	}); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped recall = %v", err)
	}
}

func TestAccountClientRoomMutations(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	routes := make(map[uint16]string)
	client.rpc = func(_ context.Context, cgi uint16, path string, _ []byte) ([]byte, error) {
		routes[cgi] = path
		switch cgi {
		case 119:
			return message(t,
				protobuf.Bytes(1, baseResponse(0)),
				protobuf.Bytes(2, protobuf.Bytes(1, []byte("Room"))),
				protobuf.Bytes(3, protobuf.Bytes(1, nil)),
				protobuf.Bytes(4, protobuf.Bytes(1, nil)),
				protobuf.Uint(5, 2),
				protobuf.Bytes(7, protobuf.Bytes(1, []byte("new@chatroom"))),
				protobuf.Bytes(8, protobuf.Buffer(nil)),
			), nil
		case 120, 179:
			return message(t,
				protobuf.Bytes(1, baseResponse(0)),
				protobuf.Uint(2, 1),
			), nil
		case 681:
			return message(t,
				protobuf.Int32(1, 0),
				protobuf.Bytes(2, message(t, protobuf.Uint(1, 1), protobuf.Uint(2, 0))),
			), nil
		case 993:
			return message(t, protobuf.Bytes(1, baseResponse(0))), nil
		default:
			t.Fatalf("unexpected CGI %d", cgi)
			return nil, nil
		}
	}
	created, err := client.CreateRoom(context.Background(), []string{"alice", "bob"}, "Room")
	if err != nil || !created.Accepted || created.RoomID != "new@chatroom" {
		t.Fatalf("create = %+v, %v", created, err)
	}
	added, err := client.AddRoomMembers(context.Background(), "new@chatroom", []string{"alice"})
	if err != nil || !added.Accepted {
		t.Fatalf("add = %+v, %v", added, err)
	}
	removed, err := client.RemoveRoomMembers(context.Background(), "new@chatroom", []string{"alice"})
	if err != nil || !removed.Accepted {
		t.Fatalf("remove = %+v, %v", removed, err)
	}
	renamed, err := client.RenameRoom(context.Background(), "new@chatroom", "Renamed")
	if err != nil || !renamed.Accepted {
		t.Fatalf("rename = %+v, %v", renamed, err)
	}
	left, err := client.LeaveRoom(context.Background(), "new@chatroom")
	if err != nil || !left.Accepted {
		t.Fatalf("leave = %+v, %v", left, err)
	}
	cleared, err := client.ClearRoomAnnouncement(context.Background(), "new@chatroom")
	if err != nil || !cleared.Accepted {
		t.Fatalf("clear announcement = %+v, %v", cleared, err)
	}
	if routes[119] != "/cgi-bin/micromsg-bin/createchatroom" ||
		routes[120] != "/cgi-bin/micromsg-bin/addchatroommember" ||
		routes[179] != "/cgi-bin/micromsg-bin/delchatroommember" ||
		routes[681] != "/cgi-bin/micromsg-bin/oplog" ||
		routes[993] != "/cgi-bin/micromsg-bin/setchatroomannouncement" {
		t.Fatalf("routes = %+v", routes)
	}

	calls := 0
	client.rpc = func(_ context.Context, cgi uint16, _ string, _ []byte) ([]byte, error) {
		calls++
		if cgi != 681 {
			t.Fatalf("cleanup CGI = %d", cgi)
		}
		code := int32(7)
		if calls == 3 {
			code = 0
		}
		return message(t,
			protobuf.Int32(1, 0),
			protobuf.Bytes(2, message(t, protobuf.Uint(1, 1), protobuf.Uint(2, uint64(uint32(code))))),
		), nil
	}
	cleanupLeft, err := client.LeaveRoom(context.Background(), "new@chatroom")
	if err != nil || !cleanupLeft.Accepted || calls != 3 {
		t.Fatalf("cleanup leave = %+v, calls = %d, %v", cleanupLeft, calls, err)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return message(t, protobuf.Bytes(1, baseResponse(-433))), nil
	}
	uncertain, err := client.AddRoomMembers(context.Background(), "new@chatroom", []string{"alice"})
	if err != nil || uncertain.Accepted || !uncertain.Uncertain || uncertain.ServiceCode != -433 {
		t.Fatalf("uncertain = %+v, %v", uncertain, err)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		t.Fatal("invalid room mutation reached the transport")
		return nil, nil
	}
	if _, err := client.AddRoomMembers(context.Background(), "new@chatroom", nil); err == nil {
		t.Fatal("empty member list accepted")
	}

	client.Zero()
	if _, err := client.CreateRoom(context.Background(), []string{"alice", "bob"}, "Room"); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped create = %v", err)
	}
}

func TestAccountClientFriendSearchAndAdd(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	routes := make(map[uint16]string)
	client.rpc = func(_ context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
		routes[cgi] = path
		switch cgi {
		case 106:
			fields, err := protobuf.Decode(request)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := protobuf.Data(fields, 2)
			if err != nil {
				t.Fatal(err)
			}
			query, err := protobuf.Decode(raw)
			if err != nil {
				t.Fatal(err)
			}
			value, _ := protobuf.Data(query, 1)
			if string(value) != "alice_wx" {
				t.Fatalf("query = %q", value)
			}
			return message(t,
				protobuf.Bytes(1, baseResponse(0)),
				protobuf.Bytes(2, protobuf.Bytes(1, []byte("alice"))),
				protobuf.Bytes(30, []byte("ticket")),
			), nil
		case 137:
			return message(t, protobuf.Bytes(1, baseResponse(0))), nil
		default:
			t.Fatalf("unexpected CGI %d", cgi)
			return nil, nil
		}
	}
	result, err := client.SearchFriend(context.Background(), "alice_wx")
	if err != nil || result.Username != "alice" {
		t.Fatalf("search = %+v, %v", result, err)
	}
	if err := client.AddFriend(context.Background(), "alice", "hello"); err != nil {
		t.Fatal(err)
	}
	if err := client.AcceptFriend(context.Background(), "alice", "ticket", 3); err != nil {
		t.Fatal(err)
	}
	if routes[106] != "/cgi-bin/micromsg-bin/searchcontact" ||
		routes[137] != "/cgi-bin/micromsg-bin/verifyuser" {
		t.Fatalf("routes = %+v", routes)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		t.Fatal("add without ticket reached the transport")
		return nil, nil
	}
	if err := client.AddFriend(context.Background(), "bob", "hello"); !errors.Is(err, ErrFriendTicketMissing) {
		t.Fatalf("missing ticket = %v", err)
	}
	client.friendTickets["alice"] = friendTicket{ticket: "ticket", scene: 3, fetched: time.Now().Add(-2 * friendTicketTTL)}
	if err := client.AddFriend(context.Background(), "alice", "hello"); !errors.Is(err, ErrFriendTicketMissing) {
		t.Fatalf("expired ticket = %v", err)
	}

	client.Zero()
	if err := client.AddFriend(context.Background(), "alice", "hello"); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped add = %v", err)
	}
}

func contactRecordRaw(t *testing.T, username, remark string) []byte {
	t.Helper()
	return message(t,
		protobuf.Bytes(1, protobuf.Bytes(1, []byte(username))),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("Nick"))),
		protobuf.Bytes(3, protobuf.Bytes(1, []byte("N"))),
		protobuf.Bytes(4, protobuf.Bytes(1, []byte(username))),
		protobuf.Uint(5, 0),
		protobuf.Bytes(6, protobuf.Buffer(nil)),
		protobuf.Uint(7, math.MaxUint32),
		protobuf.Uint(8, 0x803),
		protobuf.Uint(9, 0),
		protobuf.Bytes(10, protobuf.Bytes(1, []byte(remark))),
		protobuf.Bytes(11, protobuf.Bytes(1, []byte("old"))),
		protobuf.Bytes(12, protobuf.Bytes(1, []byte("old"))),
		protobuf.Uint(13, 0),
		protobuf.Uint(14, 0),
	)
}

func TestAccountClientContactAlias(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	routes := make(map[uint16]string)
	raw := contactRecordRaw(t, "alice", "Old")
	client.rpc = func(_ context.Context, cgi uint16, path string, _ []byte) ([]byte, error) {
		routes[cgi] = path
		switch cgi {
		case 182:
			return message(t,
				protobuf.Bytes(1, baseResponse(0)),
				protobuf.Uint(2, 1),
				protobuf.Bytes(3, raw),
				protobuf.Uint(4, 0),
			), nil
		case 681:
			return message(t,
				protobuf.Int32(1, 0),
				protobuf.Bytes(2, message(t, protobuf.Uint(1, 1), protobuf.Uint(2, 0))),
			), nil
		default:
			t.Fatalf("unexpected CGI %d", cgi)
			return nil, nil
		}
	}
	result, err := client.SetContactAlias(context.Background(), "alice", "New")
	if err != nil || !result.Accepted {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if routes[182] != "/cgi-bin/micromsg-bin/getcontact" ||
		routes[681] != "/cgi-bin/micromsg-bin/oplog" {
		t.Fatalf("routes = %+v", routes)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		t.Fatal("invalid alias reached the transport")
		return nil, nil
	}
	if _, err := client.SetContactAlias(context.Background(), "alice", " padded"); err == nil {
		t.Fatal("invalid alias accepted")
	}

	client.rpc = func(_ context.Context, cgi uint16, _ string, _ []byte) ([]byte, error) {
		if cgi != 182 {
			t.Fatalf("unexpected CGI %d", cgi)
		}
		return message(t,
			protobuf.Bytes(1, baseResponse(0)),
			protobuf.Uint(2, 1),
			protobuf.Bytes(3, message(t, protobuf.Bytes(1, nil))),
			protobuf.Uint(4, 1),
		), nil
	}
	if _, err := client.SetContactAlias(context.Background(), "alice", "New"); !errors.Is(err, ErrContactUnavailable) {
		t.Fatalf("unavailable = %v", err)
	}

	client.rpc = func(_ context.Context, cgi uint16, _ string, _ []byte) ([]byte, error) {
		switch cgi {
		case 182:
			return message(t,
				protobuf.Bytes(1, baseResponse(0)),
				protobuf.Uint(2, 1),
				protobuf.Bytes(3, raw),
				protobuf.Uint(4, 0),
			), nil
		case 681:
			return message(t,
				protobuf.Int32(1, 0),
				protobuf.Bytes(2, message(t, protobuf.Uint(1, 1), protobuf.Uint(2, 7))),
			), nil
		default:
			t.Fatalf("unexpected CGI %d", cgi)
			return nil, nil
		}
	}
	rejected, err := client.SetContactAlias(context.Background(), "alice", "New")
	if err != nil || rejected.Accepted || rejected.ServiceCode != 7 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}

	client.Zero()
	if _, err := client.SetContactAlias(context.Background(), "alice", "New"); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped = %v", err)
	}
}

func TestAccountClientCDNConfig(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	client.rpc = func(_ context.Context, cgi uint16, path string, _ []byte) ([]byte, error) {
		if cgi != 379 || path != "/cgi-bin/micromsg-bin/getcdndns" {
			t.Fatalf("route = %d %s", cgi, path)
		}
		group := message(t,
			protobuf.Uint(1, 7),
			protobuf.Uint(2, 12345),
			protobuf.Bytes(8, protobuf.Buffer([]byte("auth-key"))),
			protobuf.Bytes(6, message(t, protobuf.Bytes(1, []byte("1.2.3.4")))),
		)
		return message(t, protobuf.Bytes(1, baseResponse(0)), protobuf.Bytes(2, group)), nil
	}
	config, err := client.CDNConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if config.Version != 7 || config.UIN != 12345 || string(config.AuthKey) != "auth-key" ||
		len(config.ServerIPs) != 1 || config.ServerIPs[0] != "1.2.3.4" ||
		config.ClientOSType != state.Device.DeviceType {
		t.Fatalf("config = %+v", config)
	}
	client.Zero()
	if _, err := client.CDNConfig(context.Background()); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped config = %v", err)
	}
}

func TestAccountClientLogout(t *testing.T) {
	state := testAccountState(t)
	newClient := func() *AccountClient {
		t.Helper()
		client, err := NewAccountClient(state, AccountOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Zero)
		return client
	}
	acceptedClient := newClient()
	acceptedClient.short = &mmtls.ShortSession{AccessPSK: []byte{1}}
	acceptedClient.rpc = func(_ context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
		if cgi != 282 || path != "/cgi-bin/micromsg-bin/logout" {
			t.Fatalf("route = %d %s", cgi, path)
		}
		fields, err := protobuf.Decode(request)
		if err != nil {
			t.Fatal(err)
		}
		baseRaw, err := protobuf.Data(fields, 1)
		if err != nil {
			t.Fatal(err)
		}
		base, err := protobuf.Decode(baseRaw)
		if err != nil {
			t.Fatal(err)
		}
		if uin, err := protobuf.Scalar(base, 2); err != nil || uin != 12345 {
			t.Fatalf("uin = %d, %v", uin, err)
		}
		if deviceID, err := protobuf.Data(base, 3); err != nil || !bytes.Equal(deviceID, state.Device.DeviceID) {
			t.Fatalf("device = %x, %v", deviceID, err)
		}
		return message(t, protobuf.Bytes(1, baseResponse(0))), nil
	}
	result, err := acceptedClient.Logout(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Accepted || result.ServiceCode != 0 {
		t.Fatalf("result = %+v", result)
	}
	if acceptedClient.short != nil {
		t.Fatal("accepted logout retained the short session")
	}
	if _, err := acceptedClient.SendText(context.Background(), "alice", "hello", SendTextOptions{IdempotencyKey: "task"}); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("send after logout = %v", err)
	}
	if _, err := acceptedClient.Sync(context.Background(), nil); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("sync after logout = %v", err)
	}
	if _, err := acceptedClient.Logout(context.Background()); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("second logout = %v", err)
	}

	rejectedClient := newClient()
	rejectedClient.short = &mmtls.ShortSession{AccessPSK: []byte{1}}
	rejectedClient.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return message(t, protobuf.Bytes(1, baseResponse(13))), nil
	}
	rejected, err := rejectedClient.Logout(context.Background())
	if err != nil || rejected.Accepted || rejected.ServiceCode != 13 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	if rejectedClient.short != nil {
		t.Fatal("rejected logout retained the short session")
	}
	if _, err := rejectedClient.SendText(context.Background(), "alice", "hello", SendTextOptions{IdempotencyKey: "task"}); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("send after rejected logout = %v", err)
	}

	transportClient := newClient()
	transportClient.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return nil, errors.New("synthetic transport failure")
	}
	if _, err := transportClient.Logout(context.Background()); err == nil {
		t.Fatal("transport failure accepted")
	}
	if _, err := transportClient.SendText(context.Background(), "alice", "hello", SendTextOptions{IdempotencyKey: "task"}); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("send after unknown logout = %v", err)
	}

	closedClient := newClient()
	if err := closedClient.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := closedClient.Logout(context.Background()); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("logout after close = %v", err)
	}

	canceledClient := newClient()
	rpcCalls := 0
	canceledClient.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		rpcCalls++
		return nil, errors.New("unexpected rpc")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := canceledClient.Logout(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled logout = %v", err)
	}
	if rpcCalls != 0 {
		t.Fatalf("canceled logout made %d rpc calls", rpcCalls)
	}
	if _, err := canceledClient.SendText(context.Background(), "alice", "hello", SendTextOptions{IdempotencyKey: "task"}); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("send after canceled logout = %v", err)
	}
}

func cursorMessage(t *testing.T, key, value uint32) []byte {
	t.Helper()
	return message(t,
		protobuf.Uint(1, 1),
		protobuf.Bytes(2, message(t,
			protobuf.Uint(1, uint64(key)),
			protobuf.Uint(2, uint64(value)),
		)),
	)
}

func syncResponse(t *testing.T, code int32, flags uint32, incoming []byte, payloads ...[]byte) []byte {
	t.Helper()
	listParts := [][]byte{protobuf.Uint(1, uint64(len(payloads)))}
	for _, payload := range payloads {
		item := message(t,
			protobuf.Uint(1, 5),
			protobuf.Bytes(2, protobuf.Buffer(payload)),
		)
		listParts = append(listParts, protobuf.Bytes(2, item))
	}
	return message(t,
		protobuf.Uint(1, uint64(uint32(code))),
		protobuf.Bytes(2, message(t, listParts...)),
		protobuf.Uint(3, uint64(flags)),
		protobuf.Bytes(4, protobuf.Buffer(incoming)),
	)
}

func TestAccountClientSync(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	incoming := cursorMessage(t, 1, 2)
	payload := []byte("synthetic addmsg")
	client.rpc = func(_ context.Context, cgi uint16, path string, request []byte) ([]byte, error) {
		if cgi != 138 || path != "/cgi-bin/micromsg-bin/newsync" {
			t.Fatalf("route = %d %s", cgi, path)
		}
		fields, err := protobuf.Decode(request)
		if err != nil {
			t.Fatal(err)
		}
		cursorRaw, _ := protobuf.Data(fields, 3)
		cursor, err := protobuf.Unbuffer(cursorRaw)
		if err != nil || !bytes.Equal(cursor, []byte{0}) {
			t.Fatalf("cursor = %x, %v", cursor, err)
		}
		return syncResponse(t, 0, 1, incoming, payload), nil
	}
	batch, err := client.Sync(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Code != 0 || !batch.Continuation || len(batch.Commands) != 1 ||
		batch.Commands[0].ID != 5 || !bytes.Equal(batch.Commands[0].Payload, payload) {
		t.Fatalf("batch = %+v", batch)
	}
	if !bytes.Equal(batch.Cursor, incoming) {
		t.Fatalf("cursor = %x", batch.Cursor)
	}

	client.rpc = func(context.Context, uint16, string, []byte) ([]byte, error) {
		return syncResponse(t, 9, 0, incoming), nil
	}
	var rejected *ServiceRejected
	if _, err := client.Sync(context.Background(), nil); !errors.As(err, &rejected) || rejected.Code != 9 {
		t.Fatalf("sync rejection = %v", err)
	}
}

func TestAccountClientCloneAndZero(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	state.Cookie[0] = 99
	exported := client.ExportState()
	if exported.Cookie[0] != 1 {
		t.Fatalf("client state aliased input: %x", exported.Cookie)
	}
	exported.SessionKey[0] = 99
	again := client.ExportState()
	if again.SessionKey[0] != 0x11 {
		t.Fatalf("export aliased client state: %x", again.SessionKey)
	}
	client.Zero()
	zeroed := client.ExportState()
	for _, section := range [][]byte{zeroed.Cookie, zeroed.SessionKey, zeroed.RequestKey, zeroed.ResponseKey} {
		for _, b := range section {
			if b != 0 {
				t.Fatal("client state not zeroed")
			}
		}
	}
	if _, err := NewAccountClient(nil, AccountOptions{}); err == nil {
		t.Fatal("nil state accepted")
	}
	bad := testAccountState(t)
	bad.SessionKey = []byte{1}
	if _, err := NewAccountClient(bad, AccountOptions{}); err == nil {
		t.Fatal("invalid state accepted")
	}
}

func TestDecodeAddMessagePublic(t *testing.T) {
	payload := message(t,
		protobuf.Uint(1, 7),
		protobuf.Bytes(2, message(t, protobuf.Bytes(1, []byte("alice")))),
		protobuf.Bytes(3, message(t, protobuf.Bytes(1, []byte("wxid_synthetic")))),
		protobuf.Uint(4, 1),
		protobuf.Bytes(5, message(t, protobuf.Bytes(1, []byte("hello")))),
		protobuf.Uint(6, 123),
		protobuf.Uint(7, 456),
		protobuf.Bytes(8, protobuf.Buffer(nil)),
		protobuf.Uint(9, 999),
		protobuf.Uint(12, 42),
	)
	message, err := DecodeAddMessage(payload, "wxid_synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if message.From != "alice" || message.Peer != "alice" || message.SenderID == nil || *message.SenderID != "alice" ||
		message.Outgoing || message.ServerMessageID == nil || *message.ServerMessageID != "42" ||
		message.ContentText == nil || *message.ContentText != "hello" {
		t.Fatalf("message = %+v", message)
	}
}

func TestShortSessionValidity(t *testing.T) {
	now := time.Now()
	short := &mmtls.ShortSession{Ticket: mmtls.Ticket{Lifetime: 600}}
	if !shortSessionValid(short, now, now) {
		t.Fatal("fresh ticket rejected")
	}
	if shortSessionValid(short, now.Add(-541*time.Second), now) {
		t.Fatal("expired ticket accepted")
	}
	long := &mmtls.ShortSession{Ticket: mmtls.Ticket{Lifetime: 86400}}
	if !shortSessionValid(long, now.Add(-3599*time.Second), now) {
		t.Fatal("capped ticket rejected early")
	}
	if shortSessionValid(long, now.Add(-3600*time.Second), now) {
		t.Fatal("capped ticket accepted at one hour")
	}
	if shortSessionValid(&mmtls.ShortSession{}, now, now) {
		t.Fatal("zero-lifetime ticket accepted")
	}
}

func TestCloneShortSession(t *testing.T) {
	original := mmtls.ShortSession{
		AccessPSK: bytes.Repeat([]byte{1}, 32),
		Ticket: mmtls.Ticket{
			Kind:     1,
			Lifetime: 600,
			Reserved: 2,
			Nonce:    bytes.Repeat([]byte{3}, 12),
			Opaque:   bytes.Repeat([]byte{4}, 16),
		},
	}
	clone := cloneShortSession(original)
	original.AccessPSK[0] = 9
	original.Ticket.Opaque[0] = 9
	original.Ticket.Nonce[0] = 9
	if clone.AccessPSK[0] != 1 || clone.Ticket.Opaque[0] != 4 || clone.Ticket.Nonce[0] != 3 {
		t.Fatalf("clone aliased original: %+v", clone)
	}
	if clone.Ticket.Kind != 1 || clone.Ticket.Lifetime != 600 || clone.Ticket.Reserved != 2 {
		t.Fatalf("ticket fields changed: %+v", clone.Ticket)
	}
}
