package puppetlinux

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	model "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

type fakeMediaRuntime struct {
	fakeRuntime

	imgBytes   []byte
	fileBytes  []byte
	videoBytes []byte
	voiceBytes []byte

	imgCalls   int
	fileCalls  int
	videoCalls int
	voiceCalls int

	sentVideoName string
	sentVideoData []byte
	sentVoiceData []byte
	sentVoiceDur  uint32
}

func (f *fakeMediaRuntime) DownloadImage(_ context.Context, _ string, _ model.ImageQuality) (model.CachedBytes, error) {
	f.imgCalls++
	return model.CachedBytes{MediaType: "image/jpeg", Bytes: f.imgBytes}, nil
}

func (f *fakeMediaRuntime) DownloadFile(_ context.Context, _ string) (model.CachedBytes, error) {
	f.fileCalls++
	return model.CachedBytes{MediaType: "application/pdf", Bytes: f.fileBytes, FileName: "spec.pdf"}, nil
}

func (f *fakeMediaRuntime) DownloadVideo(_ context.Context, _ string) (model.CachedBytes, error) {
	f.videoCalls++
	return model.CachedBytes{MediaType: "video/mp4", Bytes: f.videoBytes}, nil
}

func (f *fakeMediaRuntime) DownloadVoice(_ context.Context, _, _ string) (model.CachedBytes, error) {
	f.voiceCalls++
	return model.CachedBytes{MediaType: "audio/silk", Bytes: f.voiceBytes}, nil
}

func (f *fakeMediaRuntime) SendVideo(_ context.Context, _, fileName string, data []byte, _ driver.SendOptions) (driver.VideoSendReceipt, error) {
	f.sentVideoName = fileName
	f.sentVideoData = append([]byte(nil), data...)
	return driver.VideoSendReceipt{
		AppSendReceipt: driver.AppSendReceipt{
			Accepted:        true,
			ServerMessageID: syncString("7001"),
			ClientIDMatches: true,
		},
		Content: `<msg><videomsg cdnvideourl="v1" playlength="5" /></msg>`,
	}, nil
}

func (f *fakeMediaRuntime) SendVoice(_ context.Context, _ string, silkBytes []byte, durationMS uint32, _ driver.SendOptions) (driver.VoiceSendReceipt, error) {
	f.sentVoiceData = append([]byte(nil), silkBytes...)
	f.sentVoiceDur = durationMS
	return driver.VoiceSendReceipt{
		AppSendReceipt: driver.AppSendReceipt{
			Accepted:        true,
			ServerMessageID: syncString("7002"),
			ClientIDMatches: true,
		},
		Content: `<msg><voicemsg voiceformat="4" length="20" voicelength="1000" endflag="1" /></msg>`,
	}, nil
}

type fakeTranscoder struct {
	silk []byte
	dur  uint32
}

func (t fakeTranscoder) EncodeSILK(_ context.Context, _ string, _ []byte) ([]byte, uint32, error) {
	return t.silk, t.dur, nil
}

func TestOnlineMediaDownloadCachingAndExtendedSends(t *testing.T) {
	imgBytes := testImagePayload(t, "jpeg", 16, 16)
	var silkBuf bytes.Buffer
	silkBuf.WriteByte(2)
	silkBuf.WriteString("#!SILK_V3")
	_ = binary.Write(&silkBuf, binary.LittleEndian, int16(4))
	silkBuf.Write([]byte{1, 2, 3, 4})

	rt := &fakeMediaRuntime{
		imgBytes:   imgBytes,
		fileBytes:  []byte("%PDF-1.7 test"),
		videoBytes: []byte("fake-mp4-bytes"),
		voiceBytes: silkBuf.Bytes(),
	}
	rt.syncBatches = []driver.SyncBatch{{
		Messages: []driver.SyncMessage{
			{
				Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("101"),
				Type: 3, Text: syncString(`<msg><img aeskey="00112233445566778899aabbccddeeff" cdnmidimgurl="mid1" /></msg>`),
				CreatedAt: time.Now(), DedupeKey: "img-1",
			},
			{
				Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("102"),
				Type: 49, Text: syncString(`<msg><appmsg><title>spec.pdf</title><type>6</type><appattach><cdnattachurl>f1</cdnattachurl><aeskey>00112233445566778899aabbccddeeff</aeskey></appattach></appmsg></msg>`),
				CreatedAt: time.Now(), DedupeKey: "file-1",
			},
			{
				Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("103"),
				Type: 43, Text: syncString(`<msg><videomsg aeskey="00112233445566778899aabbccddeeff" cdnvideourl="v1" /></msg>`),
				CreatedAt: time.Now(), DedupeKey: "vid-1",
			},
			{
				Peer: "alice", SenderID: syncString("alice"), ServerMessageID: syncString("104"),
				Type: 34, Text: syncString(`<msg><voicemsg length="20" voicelength="1000" /></msg>`),
				CreatedAt: time.Now(), DedupeKey: "voice-1",
			},
		},
	}}

	var received []string
	p, err := newWithDriver(Options{
		SyncInterval:    10 * time.Millisecond,
		VoiceTranscoder: fakeTranscoder{silk: silkBuf.Bytes(), dur: 1200},
	}, driverConfig{account: rt})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 4)
	p.On(schemas.PuppetEventNameMessage, func(args ...interface{}) {
		payload := args[0].(*schemas.EventMessagePayload)
		received = append(received, payload.MessageId)
		done <- struct{}{}
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	for i := 0; i < 4; i++ {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for synced media messages (got %d)", len(received))
		}
	}

	// Verify online image download + cache hit on second call.
	box, err := p.MessageImage(received[0], schemas.ImageTypeHD)
	if err != nil {
		t.Fatalf("MessageImage online: %v", err)
	}
	gotBytes, err := box.ToBytes()
	if err != nil || !bytes.Equal(gotBytes, imgBytes) {
		t.Fatalf("image bytes mismatch: %v", err)
	}
	if _, err := p.MessageImage(received[0], schemas.ImageTypeHD); err != nil {
		t.Fatal(err)
	}
	if rt.imgCalls != 1 {
		t.Fatalf("expected 1 cached image download, got %d", rt.imgCalls)
	}

	// Verify online file, video, and voice downloads through MessageFile.
	fbox, err := p.MessageFile(received[1])
	if err != nil || fbox.Name != "spec.pdf" {
		t.Fatalf("MessageFile attachment: %v, %v", fbox, err)
	}
	if got, _ := fbox.ToBytes(); string(got) != "%PDF-1.7 test" {
		t.Fatalf("attachment bytes = %q", got)
	}
	vbox, err := p.MessageFile(received[2])
	if err != nil {
		t.Fatalf("MessageFile video: %v", err)
	}
	if got, _ := vbox.ToBytes(); string(got) != "fake-mp4-bytes" {
		t.Fatalf("video bytes = %q", got)
	}
	vcbox, err := p.MessageFile(received[3])
	if err != nil || !strings.HasSuffix(vcbox.Name, ".sil") {
		t.Fatalf("MessageFile voice: %v, %v", vcbox, err)
	}

	// Verify extended MessageSendFile for video, direct SILK, and transcoded MP3.
	vidID, err := p.MessageSendFile("alice", fileTestBox(t, "clip.mp4", []byte("mp4data")))
	if err != nil || vidID == "" || rt.sentVideoName != "clip.mp4" {
		t.Fatalf("send video = %q, %v", vidID, err)
	}
	voiceID, err := p.MessageSendFile("alice", fileTestBox(t, "note.sil", silkBuf.Bytes()))
	if err != nil || voiceID == "" || !bytes.Equal(rt.sentVoiceData, silkBuf.Bytes()) {
		t.Fatalf("send silk voice = %q, %v", voiceID, err)
	}
	mp3ID, err := p.MessageSendFile("alice", fileTestBox(t, "clip.mp3", []byte("ID3fake-mp3")))
	if err != nil || mp3ID == "" || rt.sentVoiceDur != 1200 {
		t.Fatalf("send transcoded voice = %q, dur=%d, err=%v", mp3ID, rt.sentVoiceDur, err)
	}
}
