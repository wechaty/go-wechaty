package wire

import (
	"bytes"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestInitContactsAndBatchLookupAndDelete(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	req, err := InitContactsRequest("wxid_self", 10, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(req) == 0 {
		t.Fatal("empty initcontact request")
	}
	reply := mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 11),
		protobuf.Uint(3, 22),
		protobuf.Uint(4, 1),
		protobuf.Bytes(5, []byte("alice")),
		protobuf.Bytes(5, []byte("room@chatroom")),
	)
	page, err := DecodeInitContacts(reply)
	if err != nil {
		t.Fatal(err)
	}
	if page.ContactSequence != 11 || page.RoomSequence != 22 || !page.More || len(page.Usernames) != 2 {
		t.Fatalf("page = %+v", page)
	}

	batchReq, err := ContactsLookupRequest(profile, 42, []string{"alice", "bob"})
	if err != nil || len(batchReq) == 0 {
		t.Fatalf("batch request = %d, %v", len(batchReq), err)
	}
	const (
		flagContactSaved   uint32 = 0x01
		flagContactStarred uint32 = 0x40
	)
	aliceRaw := mustMessage(t,
		protobuf.Bytes(1, protobuf.Bytes(1, []byte("alice"))),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("Alice"))),
		protobuf.Uint(5, 2),
		protobuf.Uint(7, 0xffffffff),
		protobuf.Uint(8, uint64(flagContactSaved|flagContactStarred)),
		protobuf.Bytes(10, protobuf.Bytes(1, []byte("Bestie"))),
		protobuf.Uint(17, 1), // ChatRoomNotify
		protobuf.Uint(18, 3), // AddContactScene
		protobuf.Bytes(19, []byte("Guangdong")),
		protobuf.Bytes(20, []byte("Shenzhen")),
		protobuf.Bytes(21, []byte("hello")),
		protobuf.Bytes(30, []byte("alice_wx")),
		protobuf.Bytes(39, []byte("https://wx.qlogo.cn/big")),
		protobuf.Bytes(40, []byte("https://wx.qlogo.cn/small")),
	)
	unavailableSlot := mustMessage(t, protobuf.Bytes(1, nil))
	batchReply := mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 2),
		protobuf.Bytes(3, aliceRaw),
		protobuf.Bytes(3, unavailableSlot),
		protobuf.Uint(4, 0),
		protobuf.Uint(4, 1),
	)
	lookup, err := DecodeContactsLookup(batchReply, []string{"alice", "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if len(lookup.Contacts) != 1 || lookup.Contacts[0].Username != "alice" ||
		lookup.Contacts[0].Nickname != "Alice" || lookup.Contacts[0].Remark != "Bestie" ||
		lookup.Contacts[0].Alias != "alice_wx" || lookup.Contacts[0].LargeAvatarURL != "https://wx.qlogo.cn/big" ||
		lookup.Contacts[0].Sex != 2 || lookup.Contacts[0].Province != "Guangdong" ||
		lookup.Contacts[0].City != "Shenzhen" || lookup.Contacts[0].Signature != "hello" ||
		lookup.Contacts[0].BitMask != 0xffffffff ||
		lookup.Contacts[0].BitVal != flagContactSaved|flagContactStarred {
		t.Fatalf("lookup = %+v", lookup)
	}

	roomRaw := mustMessage(t,
		protobuf.Bytes(1, protobuf.Bytes(1, []byte("12345@chatroom"))),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("Engineering"))),
		protobuf.Uint(7, 0xffffffff),
		protobuf.Uint(8, 2),
		protobuf.Uint(17, 1), // ChatRoomNotify varint must not fail DecodeContactRecord
		protobuf.Bytes(46, []byte("alice")),
	)
	roomRec, err := DecodeContactRecord(roomRaw)
	if err != nil {
		t.Fatalf("DecodeContactRecord(roomRaw): %v", err)
	}
	if roomRec.Username != "12345@chatroom" || roomRec.Nickname != "Engineering" || roomRec.ChatRoomOwner != "alice" {
		t.Fatalf("roomRec = %+v", roomRec)
	}

	delPayload := mustMessage(t, protobuf.Bytes(1, protobuf.Bytes(1, []byte("alice"))), protobuf.Uint(2, 1))
	deleted, err := DecodeDeletedContact(delPayload)
	if err != nil || deleted != "alice" {
		t.Fatalf("deleted = %q, %v", deleted, err)
	}
}

func TestRoomRosterGroupDetailAndAvatars(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	if _, err := RoomRosterRequest(profile, 42, "room@chatroom", 3); err != nil {
		t.Fatal(err)
	}
	member := mustMessage(t,
		protobuf.Bytes(1, []byte("alice")),
		protobuf.Bytes(2, []byte("Alice")),
		protobuf.Bytes(3, []byte("AliceInRoom")),
		protobuf.Uint(6, 1),
	)
	rosterReply := mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, []byte("room@chatroom")),
		protobuf.Uint(3, 7),
		protobuf.Bytes(4, mustMessage(t, protobuf.Uint(1, 1), protobuf.Bytes(2, member))),
		protobuf.Bytes(5, []byte("alice")),
		protobuf.Uint(6, 2),
		protobuf.Bytes(7, mustMessage(t, protobuf.Bytes(1, []byte("alice")))),
		protobuf.Bytes(7, mustMessage(t, protobuf.Bytes(1, []byte("bob")))),
		protobuf.Uint(8, 1),
		protobuf.Bytes(9, protobuf.Bytes(1, []byte("bob"))),
		protobuf.Bytes(9, protobuf.Bytes(1, nil)),
	)
	roster, err := DecodeRoomRoster(rosterReply, "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Version != 7 || roster.Owner != "alice" || len(roster.Members) != 1 ||
		roster.Members[0].RoomDisplayName != "AliceInRoom" ||
		!roster.HasFullMemberIDs || len(roster.FullMemberIDs) != 2 ||
		!roster.HasAdminIDs || len(roster.AdminIDs) != 1 || roster.AdminIDs[0] != "bob" {
		t.Fatalf("roster = %+v", roster)
	}

	if _, err := GroupDetailRequest(profile, 42, "room@chatroom"); err != nil {
		t.Fatal(err)
	}
	detailReply := mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, []byte("Welcome!")),
		protobuf.Uint(3, 5),
		protobuf.Bytes(4, []byte("alice")),
		protobuf.Uint(5, 1700000000),
	)
	detail, err := DecodeGroupDetail(detailReply, "room@chatroom")
	if err != nil || detail.Announcement != "Welcome!" || detail.Editor != "alice" || detail.Version != 5 {
		t.Fatalf("detail = %+v, %v", detail, err)
	}

	if _, err := AvatarBatchRequest(profile, 42, []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	avatarReply := mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, mustMessage(t,
			protobuf.Bytes(1, protobuf.Buffer([]byte("img-bytes"))),
			protobuf.Bytes(2, protobuf.Bytes(1, []byte("alice"))),
		)),
	)
	avatars, err := DecodeAvatars(avatarReply, []string{"alice"})
	if err != nil || len(avatars) != 1 || avatars[0].Username != "alice" || !bytes.Equal(avatars[0].Bytes, []byte("img-bytes")) {
		t.Fatalf("avatars = %+v, %v", avatars, err)
	}

	if _, err := ValidateAvatarURL("https://wx.qlogo.cn/mmhead/ver_1/abc"); err != nil {
		t.Fatalf("valid avatar URL rejected: %v", err)
	}
	for _, bad := range []string{
		"http://127.0.0.1/a",
		"https://wx.qlogo.cn:8443/a",
		"https://evil.example/a",
		"https://user@wx.qlogo.cn/a",
		"file:///etc/passwd",
	} {
		if _, err := ValidateAvatarURL(bad); err == nil {
			t.Fatalf("bad avatar URL accepted: %q", bad)
		}
	}
}
