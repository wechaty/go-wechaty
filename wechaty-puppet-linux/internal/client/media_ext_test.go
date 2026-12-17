package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/media"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

type fakeFullCDNClient struct {
	downloadOut media.DownloadedMedia
	videoOut    media.UploadedVideo
	largeOut    media.UploadedFile
	downloadHit int
	videoHit    int
	largeHit    int
}

func (f *fakeFullCDNClient) Upload(_ context.Context, _ *media.PreparedUpload) (media.UploadedFile, error) {
	return media.UploadedFile{FileID: "f1"}, nil
}
func (f *fakeFullCDNClient) UploadImage(_ context.Context, _ *media.PreparedImage) (media.UploadedImage, error) {
	return media.UploadedImage{FileID: "i1"}, nil
}
func (f *fakeFullCDNClient) Download(_ context.Context, _ media.DownloadDescriptor) (media.DownloadedMedia, error) {
	f.downloadHit++
	return f.downloadOut, nil
}
func (f *fakeFullCDNClient) UploadVideo(_ context.Context, _ *media.PreparedVideo) (media.UploadedVideo, error) {
	f.videoHit++
	return f.videoOut, nil
}
func (f *fakeFullCDNClient) UploadLargeFile(_ context.Context, _ *media.PreparedUpload, _ uint64) (media.UploadedFile, error) {
	f.largeHit++
	return f.largeOut, nil
}

func TestAccountClientDownloadMediaVoiceAndSendVideoVoice(t *testing.T) {
	state := testAccountState(t)
	cdn := &fakeFullCDNClient{
		downloadOut: media.DownloadedMedia{Bytes: []byte("hello-media"), MD5: strings.Repeat("a", 32), SHA256: strings.Repeat("b", 64)},
		videoOut: media.UploadedVideo{
			Video:     media.UploadedFile{FileID: "vid-id-1", MD5: strings.Repeat("c", 32)},
			Thumbnail: media.UploadedFile{FileID: "thumb-id-1", MD5: strings.Repeat("d", 32)},
		},
	}
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	client.mediaFactory = func(_ wire.CDNConfig, _ time.Duration) (mediaUploader, error) {
		return cdn, nil
	}
	baseOK, _ := protobuf.Message(protobuf.Uint(1, 0))
	client.rpc = func(_ context.Context, cgi uint16, path string, _ []byte) ([]byte, error) {
		switch cgi {
		case 379:
			ep, _ := protobuf.Message(protobuf.Bytes(1, []byte("8.8.8.8")))
			grp, _ := protobuf.Message(
				protobuf.Uint(1, 1),
				protobuf.Uint(2, uint64(state.UIN)),
				protobuf.Bytes(6, ep),
				protobuf.Bytes(8, protobuf.Buffer([]byte("authkey"))),
			)
			return protobuf.Message(protobuf.Bytes(1, baseOK), protobuf.Bytes(2, grp))
		case 128:
			return protobuf.Message(
				protobuf.Uint(2, 0),
				protobuf.Bytes(7, protobuf.Buffer([]byte("silk-voice-data"))),
				protobuf.Bytes(9, baseOK),
				protobuf.Uint(11, 888),
			)
		case 149:
			return protobuf.Message(
				protobuf.Bytes(1, baseOK),
				protobuf.Bytes(2, []byte("video-client-id-123")),
				protobuf.Uint(3, 1), protobuf.Uint(4, 2), protobuf.Uint(5, 3),
				protobuf.Uint(6, 123456),
			)
		case 127:
			return protobuf.Message(
				protobuf.Uint(3, 0), protobuf.Uint(4, 0), protobuf.Uint(5, 0),
				protobuf.Bytes(6, []byte("voice-client-id-0123")),
				protobuf.Uint(7, 0), protobuf.Uint(8, 0), protobuf.Uint(9, 1),
				protobuf.Bytes(10, baseOK),
				protobuf.Uint(12, 654321),
			)
		default:
			t.Fatalf("unexpected cgi %d (%s)", cgi, path)
			return nil, nil
		}
	}

	// 1. DownloadMedia
	got, err := client.DownloadMedia(context.Background(), media.DownloadDescriptor{
		FileID: "f-cdn-1",
		AESKey: bytes.Repeat([]byte{1}, 16),
		Kind:   media.MediaFile,
	})
	if err != nil || string(got.Bytes) != "hello-media" || cdn.downloadHit != 1 {
		t.Fatalf("DownloadMedia = %+v, %v", got, err)
	}

	// 2. DownloadVoice via CGI 128
	voiceBytes, err := client.DownloadVoice(context.Background(), 888, 15, nil)
	if err != nil || string(voiceBytes) != "silk-voice-data" {
		t.Fatalf("DownloadVoice = %q, %v", voiceBytes, err)
	}

	// 3. SendVideo via CDN + CGI 149
	box := func(kind string, payload []byte) []byte {
		var b bytes.Buffer
		_ = binary.Write(&b, binary.BigEndian, uint32(len(payload)+8))
		b.WriteString(kind)
		b.Write(payload)
		return b.Bytes()
	}
	mp4 := append(box("ftyp", []byte("isom\x00\x00\x02\x00")), append(box("moov", make([]byte, 8)), box("mdat", make([]byte, 16))...)...)
	vres, err := client.SendVideo(context.Background(), "alice", "clip.mp4", mp4, SendVideoOptions{
		IdempotencyKey: "video-client-id-123",
		PlaySeconds:    4,
	})
	if err != nil || !vres.Accepted || vres.ServerMessageID == nil || *vres.ServerMessageID != "123456" || cdn.videoHit != 1 {
		t.Fatalf("SendVideo = %+v, %v", vres, err)
	}

	// 4. SendVoice via CGI 127
	var silk bytes.Buffer
	silk.WriteByte(2)
	silk.WriteString("#!SILK_V3")
	_ = binary.Write(&silk, binary.LittleEndian, int16(4))
	silk.Write([]byte{1, 2, 3, 4})
	vcres, err := client.SendVoice(context.Background(), "alice", silk.Bytes(), 0, SendAppOptions{
		IdempotencyKey: "voice-client-id-0123",
		CreatedAt:      1700000000,
	})
	if err != nil || !vcres.Accepted || vcres.ServerMessageID == nil || *vcres.ServerMessageID != "654321" {
		t.Fatalf("SendVoice = %+v, %v", vcres, err)
	}
}
