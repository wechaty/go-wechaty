package wire

import (
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func roomTestSK(value string) []byte {
	return protobuf.Bytes(1, []byte(value))
}

func roomTestMemberReply(t *testing.T, username string) []byte {
	t.Helper()
	return mustMessage(t,
		protobuf.Bytes(1, roomTestSK(username)),
		protobuf.Uint(2, 0),
		protobuf.Bytes(3, roomTestSK("Nick")),
		protobuf.Bytes(4, roomTestSK("")),
		protobuf.Bytes(5, roomTestSK("")),
		protobuf.Uint(6, 1),
		protobuf.Bytes(9, roomTestSK("")),
		protobuf.Bytes(10, roomTestSK("")),
		protobuf.Bytes(11, roomTestSK("")),
		protobuf.Uint(12, 1),
	)
}

func roomCreateResponse(t *testing.T, username string) []byte {
	t.Helper()
	return mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, roomTestSK("Room")),
		protobuf.Bytes(3, roomTestSK("")),
		protobuf.Bytes(4, roomTestSK("")),
		protobuf.Uint(5, 2),
		protobuf.Bytes(6, roomTestMemberReply(t, username)),
		protobuf.Bytes(7, roomTestSK("room@chatroom")),
		protobuf.Bytes(8, protobuf.Buffer(nil)),
	)
}

func TestRoomMutationRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	create, err := RoomMutationRequest(profile, 42, "self", RoomCreate, "", "Room",
		[]string{"alice", "bob"})
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(create)
	if err != nil {
		t.Fatal(err)
	}
	if count, _ := protobuf.Scalar(fields, 3); count != 2 {
		t.Fatalf("create count = %d", count)
	}
	if name := roomRequestText(t, fields, 2); name != "Room" {
		t.Fatalf("create name = %q", name)
	}
	if member := roomRequestMember(t, fields, 4); member != "alice" {
		t.Fatalf("create member = %q", member)
	}

	add, err := RoomMutationRequest(profile, 42, "self", RoomAddMembers, "room@chatroom", "",
		[]string{"alice"})
	if err != nil {
		t.Fatal(err)
	}
	fields, err = protobuf.Decode(add)
	if err != nil {
		t.Fatal(err)
	}
	if count, _ := protobuf.Scalar(fields, 2); count != 1 {
		t.Fatalf("add count = %d", count)
	}
	if target := roomRequestText(t, fields, 4); target != "room@chatroom" {
		t.Fatalf("add target = %q", target)
	}
	if member := roomRequestMember(t, fields, 3); member != "alice" {
		t.Fatalf("add member = %q", member)
	}
	if _, err := protobuf.Scalar(fields, 5); err == nil {
		t.Fatal("add request contained removal field")
	}

	remove, err := RoomMutationRequest(profile, 42, "self", RoomRemoveMembers, "room@chatroom", "",
		[]string{"alice"})
	if err != nil {
		t.Fatal(err)
	}
	fields, err = protobuf.Decode(remove)
	if err != nil {
		t.Fatal(err)
	}
	if target, _ := protobuf.Data(fields, 4); string(target) != "room@chatroom" {
		t.Fatalf("remove target = %q", target)
	}
	if zero, _ := protobuf.Scalar(fields, 5); zero != 0 {
		t.Fatalf("remove field 5 = %d", zero)
	}
	if member := roomRequestMember(t, fields, 3); member != "alice" {
		t.Fatalf("remove member = %q", member)
	}

	invalid := []struct {
		name    string
		kind    RoomMutationKind
		room    string
		title   string
		members []string
	}{
		{"invalid kind", 0, "", "", []string{"alice", "bob"}},
		{"too few create members", RoomCreate, "", "", []string{"alice"}},
		{"own member", RoomCreate, "", "", []string{"alice", "self"}},
		{"duplicate member", RoomCreate, "", "", []string{"alice", "alice"}},
		{"group member", RoomCreate, "", "", []string{"alice", "room@chatroom"}},
		{"empty add members", RoomAddMembers, "room@chatroom", "", nil},
		{"ordinary add target", RoomAddMembers, "alice", "", []string{"bob"}},
		{"control title", RoomCreate, "", "bad\x01title", []string{"alice", "bob"}},
		{"long title", RoomCreate, "", strings.Repeat("a", maxRoomTitleBytes+1), []string{"alice", "bob"}},
		{"too many members", RoomAddMembers, "room@chatroom", "", make([]string, maxRoomMembers+1)},
	}
	for _, c := range invalid {
		t.Run(c.name, func(t *testing.T) {
			members := c.members
			if c.name == "too many members" {
				for i := range members {
					members[i] = "member" + string(rune('a'+i%26))
				}
			}
			if _, err := RoomMutationRequest(profile, 42, "self", c.kind, c.room, c.title, members); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
}

func roomRequestText(t *testing.T, fields []protobuf.Field, number uint32) string {
	t.Helper()
	raw, err := protobuf.Data(fields, number)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := protobuf.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	value, err := protobuf.Data(nested, 1)
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func roomRequestMember(t *testing.T, fields []protobuf.Field, number uint32) string {
	t.Helper()
	var raw []byte
	for _, field := range fields {
		if field.Number == number && field.Value.Type == protobuf.BytesValue {
			raw = field.Value.Bytes
			break
		}
	}
	if raw == nil {
		t.Fatal("missing member field")
	}
	nested, err := protobuf.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	inner, err := protobuf.Data(nested, 1)
	if err != nil {
		t.Fatal(err)
	}
	sk, err := protobuf.Decode(inner)
	if err != nil {
		t.Fatal(err)
	}
	value, err := protobuf.Data(sk, 1)
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func TestDecodeRoomMutation(t *testing.T) {
	created, err := DecodeRoomMutation(roomCreateResponse(t, "alice"), RoomCreate, []string{"alice", "bob"})
	if err != nil || !created.Accepted || created.RoomID != "room@chatroom" {
		t.Fatalf("created = %+v, %v", created, err)
	}
	added, err := DecodeRoomMutation(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, roomTestMemberReply(t, "alice")),
	), RoomAddMembers, []string{"alice"})
	if err != nil || !added.Accepted {
		t.Fatalf("added = %+v, %v", added, err)
	}
	removed, err := DecodeRoomMutation(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, mustMessage(t, protobuf.Bytes(1, roomTestSK("alice")))),
	), RoomRemoveMembers, []string{"alice"})
	if err != nil || !removed.Accepted {
		t.Fatalf("removed = %+v, %v", removed, err)
	}
	uncertain, err := DecodeRoomMutation(mustMessage(t,
		protobuf.Bytes(1, baseCode(^uint64(432))),
	), RoomAddMembers, []string{"alice"})
	if err != nil || uncertain.Accepted || !uncertain.Uncertain || uncertain.ServiceCode != -433 {
		t.Fatalf("uncertain = %+v, %v", uncertain, err)
	}
	if _, err := DecodeRoomMutation(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, roomTestSK("Room")),
		protobuf.Bytes(3, roomTestSK("")),
		protobuf.Bytes(4, roomTestSK("")),
		protobuf.Uint(5, 1),
		protobuf.Bytes(7, roomTestSK("")),
		protobuf.Bytes(8, protobuf.Buffer(nil)),
	), RoomCreate, []string{"alice"}); err == nil {
		t.Fatal("missing created group accepted")
	}
	if _, err := DecodeRoomMutation(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, roomTestMemberReply(t, "mallory")),
	), RoomAddMembers, []string{"alice"}); err == nil {
		t.Fatal("foreign member reply accepted")
	}
	if _, err := DecodeRoomMutation(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, protobuf.Uint(1, 0)),
	), RoomAddMembers, []string{"alice"}); err == nil {
		t.Fatal("invalid member reply accepted")
	}
}
