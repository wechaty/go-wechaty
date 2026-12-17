package wire

import (
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestRoomClearAnnouncement(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := RoomClearAnnouncementRequest(profile, 42, "self", "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	if room, _ := protobuf.Data(fields, 2); string(room) != "room@chatroom" {
		t.Fatalf("room = %q", room)
	}
	if value, present, err := protobuf.OptionalData(fields, 3); err != nil || !present || len(value) != 0 {
		t.Fatalf("field 3 = %q, %t, %v", value, present, err)
	}
	if value, present, err := protobuf.OptionalData(fields, 5); err != nil || !present || len(value) != 0 {
		t.Fatalf("field 5 = %q, %t, %v", value, present, err)
	}
	if flag, _ := protobuf.Scalar(fields, 8); flag != 1 {
		t.Fatalf("field 8 = %d", flag)
	}
	if _, err := RoomClearAnnouncementRequest(profile, 42, "self", "alice"); err == nil {
		t.Fatal("ordinary contact accepted")
	}
	if _, err := RoomClearAnnouncementRequest(profile, 42, "bad owner", "room@chatroom"); err == nil {
		t.Fatal("invalid owner accepted")
	}

	accepted, err := DecodeRoomClearAnnouncement(mustMessage(t, protobuf.Bytes(1, baseCode(0))))
	if err != nil || !accepted.Accepted || accepted.ServiceCode != 0 || accepted.Uncertain {
		t.Fatalf("accepted = %+v, %v", accepted, err)
	}
	rejected, err := DecodeRoomClearAnnouncement(mustMessage(t, protobuf.Bytes(1, baseCode(7))))
	if err != nil || rejected.Accepted || rejected.ServiceCode != 7 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	uncertain, err := DecodeRoomClearAnnouncement(mustMessage(t, protobuf.Bytes(1, baseCode(^uint64(432)))))
	if err != nil || uncertain.Accepted || !uncertain.Uncertain || uncertain.ServiceCode != -433 {
		t.Fatalf("uncertain = %+v, %v", uncertain, err)
	}
}
