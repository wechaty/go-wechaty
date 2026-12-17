package wire

import (
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func roomOplogPayload(t *testing.T, body []byte) (uint32, []byte) {
	t.Helper()
	outer, err := protobuf.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	listRaw, err := protobuf.Data(outer, 1)
	if err != nil {
		t.Fatal(err)
	}
	list, err := protobuf.Decode(listRaw)
	if err != nil {
		t.Fatal(err)
	}
	if count, _ := protobuf.Scalar(list, 1); count != 1 {
		t.Fatalf("list count = %d", count)
	}
	itemRaw, err := protobuf.Data(list, 2)
	if err != nil {
		t.Fatal(err)
	}
	item, err := protobuf.Decode(itemRaw)
	if err != nil {
		t.Fatal(err)
	}
	opcode, err := protobuf.Scalar(item, 1)
	if err != nil {
		t.Fatal(err)
	}
	bufferRaw, err := protobuf.Data(item, 2)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protobuf.Unbuffer(bufferRaw)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(opcode), payload
}

func TestRoomOplogRequests(t *testing.T) {
	rename, err := RoomRenameRequest("self", "room@chatroom", "New name")
	if err != nil {
		t.Fatal(err)
	}
	opcode, payload := roomOplogPayload(t, rename)
	if opcode != 27 {
		t.Fatalf("rename opcode = %d", opcode)
	}
	fields, err := protobuf.Decode(payload)
	if err != nil {
		t.Fatal(err)
	}
	if room := roomRequestText(t, fields, 1); room != "room@chatroom" {
		t.Fatalf("rename room = %q", room)
	}
	if name := roomRequestText(t, fields, 2); name != "New name" {
		t.Fatalf("rename name = %q", name)
	}

	leave, err := RoomLeaveRequests("self", "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if len(leave) != 3 {
		t.Fatalf("leave steps = %d", len(leave))
	}
	for index, want := range []uint32{4, 7, 16} {
		opcode, payload = roomOplogPayload(t, leave[index])
		if opcode != want {
			t.Fatalf("leave step %d opcode = %d", index, opcode)
		}
		fields, err = protobuf.Decode(payload)
		if err != nil {
			t.Fatal(err)
		}
		if room := roomRequestText(t, fields, 1); room != "room@chatroom" {
			t.Fatalf("leave step %d room = %q", index, room)
		}
		if index == 2 {
			if own := roomRequestText(t, fields, 2); own != "self" {
				t.Fatalf("leave own = %q", own)
			}
		}
	}

	for _, name := range []string{"", " ", "\t", "bad\x01name", strings.Repeat("a", maxRoomTitleBytes+1)} {
		if _, err := RoomRenameRequest("self", "room@chatroom", name); err == nil {
			t.Fatalf("rename %q accepted", name)
		}
	}
	if _, err := RoomRenameRequest("self", "alice", "Name"); err == nil {
		t.Fatal("ordinary rename target accepted")
	}
	if _, err := RoomLeaveRequests("bad owner", "room@chatroom"); err == nil {
		t.Fatal("invalid owner accepted")
	}
	if _, err := RoomLeaveRequests("self", "alice"); err == nil {
		t.Fatal("ordinary leave target accepted")
	}
}

func TestDecodeRoomOplog(t *testing.T) {
	accepted, err := DecodeRoomOplog(mustMessage(t,
		protobuf.Int32(1, 0),
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 1), protobuf.Uint(2, 0))),
	))
	if err != nil || !accepted.Accepted || accepted.ServiceCode != 0 || accepted.Uncertain {
		t.Fatalf("accepted = %+v, %v", accepted, err)
	}
	buffered, err := DecodeRoomOplog(mustMessage(t,
		protobuf.Int32(1, 0),
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 1),
			protobuf.Bytes(2, protobuf.Varint(0)))),
	))
	if err != nil || !buffered.Accepted {
		t.Fatalf("buffered = %+v, %v", buffered, err)
	}
	rejected, err := DecodeRoomOplog(mustMessage(t,
		protobuf.Int32(1, 0),
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 1), protobuf.Uint(2, 7))),
	))
	if err != nil || rejected.Accepted || rejected.ServiceCode != 7 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	uncertain, err := DecodeRoomOplog(mustMessage(t,
		protobuf.Int32(1, 0),
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 1),
			protobuf.Bytes(2, protobuf.Varint(^uint64(432))))),
	))
	if err != nil || uncertain.Accepted || !uncertain.Uncertain || uncertain.ServiceCode != -433 {
		t.Fatalf("command uncertain = %+v, %v", uncertain, err)
	}
	outerUncertain, err := DecodeRoomOplog(mustMessage(t, protobuf.Int32(1, -433)))
	if err != nil || outerUncertain.Accepted || !outerUncertain.Uncertain || outerUncertain.ServiceCode != -433 {
		t.Fatalf("outer uncertain = %+v, %v", outerUncertain, err)
	}
	if _, err := DecodeRoomOplog(mustMessage(t,
		protobuf.Int32(1, 0),
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 2), protobuf.Uint(2, 0))),
	)); err == nil {
		t.Fatal("wrong command count accepted")
	}
	if _, err := DecodeRoomOplog(mustMessage(t,
		protobuf.Int32(1, 0),
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 1),
			protobuf.Bytes(2, []byte{0x80}))),
	)); err == nil {
		t.Fatal("malformed command varint accepted")
	}
	if _, err := DecodeRoomOplog(mustMessage(t, protobuf.Int32(1, 0), protobuf.Uint(2, 0))); err == nil {
		t.Fatal("non-bytes command wrapper accepted")
	}
}
