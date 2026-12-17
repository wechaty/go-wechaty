package wire

import (
	"bytes"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestImageSendRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	key := bytes.Repeat([]byte{0x11}, 16)
	digest := strings.Repeat("AB", 16)
	request, err := ImageSendRequest(profile, 42, "self", "alice", "client", key,
		digest, 500, 80, 160, 90, "file-id")
	if err != nil {
		t.Fatal(err)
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
	if uin, err := protobuf.Scalar(base, 2); err != nil || uin != 42 {
		t.Fatalf("uin = %d, %v", uin, err)
	}
	for number, want := range map[uint32]string{2: "client", 3: "self", 4: "alice"} {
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
	for number, want := range map[uint32]uint64{5: 80, 6: 0, 7: 80, 9: 3, 11: 0, 12: 2, 13: 0,
		18: 1, 19: 0, 20: 500, 22: 80, 23: 90, 24: 160, 28: 0, 30: 0, 36: 0, 41: 0} {
		value, err := protobuf.Scalar(fields, number)
		if err != nil || value != want {
			t.Fatalf("field %d = %d, %v", number, value, err)
		}
	}
	bufferRaw, err := protobuf.Data(fields, 8)
	if err != nil {
		t.Fatal(err)
	}
	buffer, err := protobuf.Decode(bufferRaw)
	if err != nil {
		t.Fatal(err)
	}
	if length, err := protobuf.Scalar(buffer, 1); err != nil || length != 0 {
		t.Fatalf("buffer length = %d, %v", length, err)
	}
	if data, present, err := protobuf.OptionalData(buffer, 2); err != nil || !present || len(data) != 0 {
		t.Fatalf("buffer data = %q, %t, %v", data, present, err)
	}
	for number, want := range map[uint32]string{
		16: "file-id", 17: strings.Repeat("11", 16), 21: "file-id",
		25: strings.Repeat("11", 16), 27: strings.ToLower(digest),
	} {
		value, err := protobuf.Data(fields, number)
		if err != nil || string(value) != want {
			t.Fatalf("field %d = %q, %v", number, value, err)
		}
	}
	if value, present, err := protobuf.OptionalData(fields, 15); err != nil || !present || len(value) != 0 {
		t.Fatalf("field 15 = %q, %t, %v", value, present, err)
	}

	bad := []struct {
		name     string
		key      []byte
		digest   string
		standard uint32
		thumb    uint32
		width    uint32
		height   uint32
		fileID   string
	}{
		{"short key", key[:15], digest, 500, 80, 160, 90, "file-id"},
		{"bad MD5", key, "not-md5", 500, 80, 160, 90, "file-id"},
		{"zero standard", key, digest, 0, 80, 160, 90, "file-id"},
		{"zero thumbnail", key, digest, 500, 0, 160, 90, "file-id"},
		{"zero width", key, digest, 500, 80, 0, 90, "file-id"},
		{"wide thumbnail", key, digest, 500, 80, 8193, 90, "file-id"},
		{"empty file id", key, digest, 500, 80, 160, 90, ""},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			if _, err := ImageSendRequest(profile, 42, "self", "alice", "client", c.key,
				c.digest, c.standard, c.thumb, c.width, c.height, c.fileID); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
	if _, err := ImageSendRequest(profile, 42, "self", strings.Repeat("a", 513), "client", key,
		digest, 500, 80, 160, 90, "file-id"); err == nil {
		t.Fatal("long destination accepted")
	}
	if _, err := ImageSendRequest(profile, 42, "self", "alice", strings.Repeat("a", 4097), key,
		digest, 500, 80, 160, 90, "file-id"); err == nil {
		t.Fatal("long client ID accepted")
	}
}

func imageSendResponse(t *testing.T, clientID, sender, destination string, serverID uint64) []byte {
	t.Helper()
	return mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 0),
		protobuf.Uint(6, 0),
		protobuf.Uint(7, 0),
		protobuf.Uint(8, 0),
		protobuf.Uint(9, 0),
		protobuf.Bytes(3, mustMessage(t, protobuf.Bytes(1, []byte(clientID)))),
		protobuf.Bytes(4, mustMessage(t, protobuf.Bytes(1, []byte(sender)))),
		protobuf.Bytes(5, mustMessage(t, protobuf.Bytes(1, []byte(destination)))),
		protobuf.Uint(10, serverID),
		protobuf.Bytes(11, []byte("extra")),
	)
}

func TestDecodeImageSend(t *testing.T) {
	accepted, err := DecodeImageSend(imageSendResponse(t, "client", "self", "alice", 999), "client", "self", "alice")
	if err != nil || !accepted.Accepted || accepted.ServerMessageID == nil ||
		*accepted.ServerMessageID != "999" || !accepted.ClientIDMatches {
		t.Fatalf("accepted = %+v, %v", accepted, err)
	}
	unmatched, err := DecodeImageSend(imageSendResponse(t, "client", "self", "other", 999), "client", "self", "alice")
	if err != nil || !unmatched.Accepted || unmatched.ClientIDMatches {
		t.Fatalf("unmatched = %+v, %v", unmatched, err)
	}
	rejected, err := DecodeImageSend(mustMessage(t, protobuf.Bytes(1, baseCode(7))), "client", "self", "alice")
	if err != nil || rejected.Accepted || rejected.ServiceCode != 7 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	if _, err := DecodeImageSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 0), protobuf.Uint(6, 0), protobuf.Uint(7, 0), protobuf.Uint(8, 0), protobuf.Uint(9, 0),
		protobuf.Bytes(3, mustMessage(t, protobuf.Bytes(1, []byte("client")))),
		protobuf.Bytes(4, mustMessage(t, protobuf.Bytes(1, []byte("self")))),
		protobuf.Bytes(5, mustMessage(t, protobuf.Bytes(1, []byte("alice")))),
	), "client", "self", "alice"); err == nil {
		t.Fatal("missing server ID accepted")
	}
	if _, err := DecodeImageSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(6, 0), protobuf.Uint(7, 0), protobuf.Uint(8, 0), protobuf.Uint(9, 0),
		protobuf.Bytes(3, mustMessage(t, protobuf.Bytes(1, []byte("client")))),
		protobuf.Bytes(4, mustMessage(t, protobuf.Bytes(1, []byte("self")))),
		protobuf.Bytes(5, mustMessage(t, protobuf.Bytes(1, []byte("alice")))),
		protobuf.Uint(10, 999),
	), "client", "self", "alice"); err == nil {
		t.Fatal("missing scalar accepted")
	}
	if _, err := DecodeImageSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 0), protobuf.Uint(6, 0), protobuf.Uint(7, 0), protobuf.Uint(8, 0), protobuf.Uint(9, 0),
		protobuf.Bytes(3, mustMessage(t, protobuf.Bytes(1, []byte{0xff}))),
		protobuf.Bytes(4, mustMessage(t, protobuf.Bytes(1, []byte("self")))),
		protobuf.Bytes(5, mustMessage(t, protobuf.Bytes(1, []byte("alice")))),
		protobuf.Uint(10, 999),
	), "client", "self", "alice"); err == nil {
		t.Fatal("invalid correlation accepted")
	}
	if _, err := DecodeImageSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 0), protobuf.Uint(6, 0), protobuf.Uint(7, 0), protobuf.Uint(8, 0), protobuf.Uint(9, 0),
		protobuf.Bytes(3, mustMessage(t, protobuf.Bytes(1, []byte("client")))),
		protobuf.Bytes(4, mustMessage(t, protobuf.Bytes(1, []byte("self")))),
		protobuf.Bytes(5, mustMessage(t, protobuf.Bytes(1, []byte("alice")))),
		protobuf.Uint(10, 999),
		protobuf.Bytes(11, []byte{0xff}),
	), "client", "self", "alice"); err == nil {
		t.Fatal("invalid optional text accepted")
	}
}
