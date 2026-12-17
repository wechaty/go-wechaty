package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestDecodeLargeCDNConfig(t *testing.T) {
	const accountUIN uint32 = 123
	const safeUIN uint32 = 0xf1234567

	group := func(uin uint32) []byte {
		ep, _ := protobuf.Message(protobuf.Bytes(1, []byte("8.8.8.8")))
		auth := make([]byte, 73)
		for i := range auth {
			auth[i] = 7
		}
		b, _ := protobuf.Message(
			protobuf.Uint(1, 1),
			protobuf.Uint(2, uint64(uin)),
			protobuf.Bytes(6, ep),
			protobuf.Bytes(8, protobuf.Buffer(auth)),
		)
		return b
	}
	rule := func(seq, biz, app, fileType, op, proID uint32) []byte {
		b, _ := protobuf.Message(
			protobuf.Uint(1, uint64(seq)),
			protobuf.Uint(2, uint64(biz)),
			protobuf.Uint(3, uint64(app)),
			protobuf.Uint(4, uint64(fileType)),
			protobuf.Uint(5, uint64(op)),
			protobuf.Uint(6, uint64(proID)),
		)
		return b
	}
	cfg := func(id uint32, ip [4]byte, authByte byte) []byte {
		auth := bytes.Repeat([]byte{authByte}, 73)
		ipVal := binary.LittleEndian.Uint32(ip[:])
		b, _ := protobuf.Message(
			protobuf.Uint(1, uint64(id)),
			protobuf.Uint(2, uint64(1000+id)),
			protobuf.Int32(3, int32(ipVal)),
			protobuf.Uint(7, 443),
			protobuf.Bytes(8, auth),
		)
		return b
	}
	safeUINVar := safeUIN
	table, _ := protobuf.Message(
		protobuf.Uint(1, 1),
		protobuf.Int32(2, int32(safeUINVar)),
		protobuf.Uint(3, 1234),
		protobuf.Uint(4, 56),
		protobuf.Uint(5, 78),
		protobuf.Bytes(7, cfg(4, [4]byte{9, 9, 9, 9}, 4)),
		protobuf.Bytes(7, cfg(1, [4]byte{8, 8, 8, 200}, 1)),
		protobuf.Bytes(8, rule(12, 1, 0, 0, 0, 4)),
		protobuf.Bytes(8, rule(2, 11, 0, 7, 0, 4)),
		protobuf.Bytes(8, rule(3, 1, 0, 7, 1, 1)),
	)
	baseOK, _ := protobuf.Message(protobuf.Uint(1, 0))
	reply, _ := protobuf.Message(
		protobuf.Bytes(1, baseOK),
		protobuf.Bytes(2, group(accountUIN)),
		protobuf.Bytes(7, group(safeUIN)),
		protobuf.Bytes(6, protobuf.Buffer(table)),
	)

	got, err := DecodeLargeCDNConfig(reply, accountUIN, -227271398, "UnifiedPCLinux x86_64", LargeCDNUpload)
	if err != nil {
		t.Fatalf("DecodeLargeCDNConfig(Upload): %v", err)
	}
	if got.UIN != safeUIN || got.FrontID != 1001 || len(got.ServerIPs) != 1 || got.ServerIPs[0] != "8.8.8.200" {
		t.Fatalf("unexpected upload config: %+v", got)
	}
	if got.Location == nil || got.Location.Province != 1234 || got.Location.City != 56 || got.Location.ISP != 78 {
		t.Fatalf("unexpected location: %+v", got.Location)
	}
	dl, err := DecodeLargeCDNConfig(reply, accountUIN, -227271398, "UnifiedPCLinux x86_64", LargeCDNDownload)
	if err != nil {
		t.Fatalf("DecodeLargeCDNConfig(Download): %v", err)
	}
	if dl.FrontID != 1004 || dl.ServerIPs[0] != "9.9.9.9" {
		t.Fatalf("unexpected download config: %+v", dl)
	}
}

func TestVoiceDownloadAndUploadWire(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux")
	if err != nil {
		t.Fatal(err)
	}
	req, err := VoiceDownloadRequest(profile, 42, 777, 10, 4)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(req)
	if err != nil {
		t.Fatal(err)
	}
	if off, _ := protobuf.Scalar(fields, 2); off != 4 {
		t.Fatalf("offset = %d", off)
	}
	if ln, _ := protobuf.Scalar(fields, 3); ln != 6 {
		t.Fatalf("length = %d", ln)
	}
	if sid, _ := protobuf.Scalar(fields, 6); sid != 777 {
		t.Fatalf("serverID = %d", sid)
	}

	baseOK, _ := protobuf.Message(protobuf.Uint(1, 0))
	reply, _ := protobuf.Message(
		protobuf.Uint(2, 4),
		protobuf.Bytes(7, protobuf.Buffer([]byte("abcdef"))),
		protobuf.Bytes(9, baseOK),
		protobuf.Uint(11, 777),
	)
	chunk, err := DecodeVoiceDownload(reply, 777, 10, 4)
	if err != nil {
		t.Fatal(err)
	}
	if !chunk.Complete || string(chunk.Bytes) != "abcdef" || chunk.NextOffset != 10 {
		t.Fatalf("chunk = %+v", chunk)
	}

	cancelled, _ := protobuf.Message(protobuf.Bytes(9, baseOK), protobuf.Uint(10, 1))
	if _, err := DecodeVoiceDownload(cancelled, 777, 10, 0); !errors.Is(err, ErrVoiceCancelled) {
		t.Fatalf("expected ErrVoiceCancelled, got %v", err)
	}

	// Multi-range VoiceUpload
	encoded := append([]byte{2}, []byte("#!SILK_V3")...)
	encoded = append(encoded, bytes.Repeat([]byte{0x44}, VoiceUploadChunkBytes+500)...)
	up, err := NewVoiceUpload("filehelper", "voice-client-id-01", 1700000000, 3000, encoded)
	if err != nil {
		t.Fatal(err)
	}
	if up.IsFinal() {
		t.Fatal("expected multi-chunk upload")
	}
	r1, err := up.Request(profile, 42, "wxid_self")
	if err != nil {
		t.Fatal(err)
	}
	f1, _ := protobuf.Decode(r1)
	if ef, _ := protobuf.Scalar(f1, 9); ef != 0 {
		t.Fatalf("chunk1 endflag = %d", ef)
	}
	progReply, _ := protobuf.Message(
		protobuf.Uint(3, 0),
		protobuf.Uint(4, uint64(VoiceUploadChunkBytes)),
		protobuf.Bytes(6, []byte("voice-client-id-01")),
		protobuf.Uint(7, 77),
		protobuf.Uint(9, 0),
		protobuf.Bytes(10, baseOK),
	)
	if res, err := up.AcceptReply(progReply); err != nil || res != nil {
		t.Fatalf("chunk1 accept = %v, %v", res, err)
	}
	if !up.IsFinal() {
		t.Fatal("expected final chunk")
	}
	r2, err := up.Request(profile, 42, "wxid_self")
	if err != nil {
		t.Fatal(err)
	}
	f2, _ := protobuf.Decode(r2)
	if sid, _ := protobuf.Scalar(f2, 6); sid != 77 {
		t.Fatalf("chunk2 serverMsgID = %d", sid)
	}
	if ef, _ := protobuf.Scalar(f2, 9); ef != 1 {
		t.Fatalf("chunk2 endflag = %d", ef)
	}
	finalReply, _ := protobuf.Message(
		protobuf.Uint(3, 0), protobuf.Uint(4, 0), protobuf.Uint(5, 0),
		protobuf.Bytes(6, []byte("voice-client-id-01")),
		protobuf.Uint(7, 0), protobuf.Uint(8, 0), protobuf.Uint(9, 1),
		protobuf.Bytes(10, baseOK),
		protobuf.Uint(12, 9001),
	)
	res, err := up.AcceptReply(finalReply)
	if err != nil || res == nil || !res.Accepted || res.ServerMessageID == nil || *res.ServerMessageID != "9001" {
		t.Fatalf("final voice result = %+v, %v", res, err)
	}
}

func TestVideoSendAndFileReservationWire(t *testing.T) {
	profile, err := NewDeviceProfile("UnifiedPCLinux")
	if err != nil {
		t.Fatal(err)
	}
	req, err := VideoSendRequest(profile, 42, "wxid_self", VideoSendParams{
		Destination: "alice",
		ClientID:    "vid-client-1",
		PlaySeconds: 12,
		VideoFileID: "video-cdn-id",
		VideoAESKey: bytes.Repeat([]byte{1}, 16),
		VideoMD5:    strings.Repeat("a", 32),
		VideoBytes:  1024,
		ThumbFileID: "thumb-cdn-id",
		ThumbAESKey: bytes.Repeat([]byte{2}, 16),
		ThumbBytes:  256,
		ThumbWidth:  160,
		ThumbHeight: 120,
	})
	if err != nil {
		t.Fatal(err)
	}
	vf, err := protobuf.Decode(req)
	if err != nil {
		t.Fatal(err)
	}
	if play, _ := protobuf.Scalar(vf, 11); play != 12 {
		t.Fatalf("playSeconds = %d", play)
	}
	baseOK, _ := protobuf.Message(protobuf.Uint(1, 0))
	vReply, _ := protobuf.Message(
		protobuf.Bytes(1, baseOK),
		protobuf.Bytes(2, []byte("vid-client-1")),
		protobuf.Uint(3, 1), protobuf.Uint(4, 2), protobuf.Uint(5, 3),
		protobuf.Uint(6, 555666),
	)
	vRes, err := DecodeVideoSend(vReply, "vid-client-1")
	if err != nil || !vRes.Accepted || !vRes.ClientIDMatches || vRes.ServerMessageID == nil || *vRes.ServerMessageID != "555666" {
		t.Fatalf("video result = %+v, %v", vRes, err)
	}

	resReq, err := FileUploadReservationRequest(profile, 42, "alice", "prog-1", "archive.zip", 30<<20, strings.Repeat("b", 32))
	if err != nil {
		t.Fatal(err)
	}
	if len(resReq) == 0 {
		t.Fatal("empty reservation request")
	}
	resReply, _ := protobuf.Message(
		protobuf.Bytes(1, baseOK),
		protobuf.Bytes(2, []byte("v1_c3ludGhldGlj")),
		protobuf.Uint(3, 888999),
	)
	res, err := DecodeFileUploadReservation(resReply)
	if err != nil || res.OverwriteNewMsgID != 888999 || res.FileUploadToken != "v1_c3ludGhldGlj" {
		t.Fatalf("reservation = %+v, %v", res, err)
	}
}
