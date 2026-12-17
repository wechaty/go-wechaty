package wire

import (
	"errors"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestFriendSearchRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := FriendSearchRequest(profile, 42, "alice_wx")
	if err != nil {
		t.Fatal(err)
	}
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
	if value, _ := protobuf.Data(query, 1); string(value) != "alice_wx" {
		t.Fatalf("query = %q", value)
	}
	if scene, _ := protobuf.Scalar(fields, 6); scene != 1 {
		t.Fatalf("scene = %d", scene)
	}
	if _, err := FriendSearchRequest(profile, 42, ""); err == nil {
		t.Fatal("empty query accepted")
	}
	if _, err := FriendSearchRequest(profile, 42, "bad\x01query"); err == nil {
		t.Fatal("control query accepted")
	}
}

func TestDecodeFriendSearch(t *testing.T) {
	result, err := DecodeFriendSearch(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("alice"))),
		protobuf.Bytes(30, []byte("ticket")),
	))
	if err != nil || result.Username != "alice" || result.Ticket != "ticket" || result.Scene != 3 {
		t.Fatalf("result = %+v, %v", result, err)
	}
	withoutTicket, err := DecodeFriendSearch(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("alice"))),
	))
	if err != nil || withoutTicket.Ticket != "" {
		t.Fatalf("without ticket = %+v, %v", withoutTicket, err)
	}
	_, err = DecodeFriendSearch(mustMessage(t,
		protobuf.Bytes(1, baseCode(5)),
	))
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 5 {
		t.Fatalf("rejection = %v", err)
	}
	if _, err := DecodeFriendSearch(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, protobuf.Bytes(1, nil)),
	)); err == nil {
		t.Fatal("empty username accepted")
	}
	if _, err := DecodeFriendSearch(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("alice"))),
		protobuf.Uint(30, 1),
	)); err == nil {
		t.Fatal("invalid ticket type accepted")
	}
}

func TestFriendAddRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := FriendAddRequest(profile, 42, "alice@stranger", "ticket", "hello", 3)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	if operation, _ := protobuf.Scalar(fields, 2); operation != 2 {
		t.Fatalf("operation = %d", operation)
	}
	if count, _ := protobuf.Scalar(fields, 3); count != 1 {
		t.Fatalf("count = %d", count)
	}
	rawUser, err := protobuf.Data(fields, 4)
	if err != nil {
		t.Fatal(err)
	}
	user, err := protobuf.Decode(rawUser)
	if err != nil {
		t.Fatal(err)
	}
	if username, _ := protobuf.Data(user, 1); string(username) != "alice@stranger" {
		t.Fatalf("username = %q", username)
	}
	if ticket, _ := protobuf.Data(user, 2); string(ticket) != "ticket" {
		t.Fatalf("ticket = %q", ticket)
	}
	if message, _ := protobuf.Data(fields, 5); string(message) != "hello" {
		t.Fatalf("message = %q", message)
	}
	if count, _ := protobuf.Scalar(fields, 6); count != 1 {
		t.Fatalf("field 6 = %d", count)
	}
	rawScene, err := protobuf.Data(fields, 7)
	if err != nil {
		t.Fatal(err)
	}
	offset := 0
	scene, err := protobuf.ReadVarint(rawScene, &offset)
	if err != nil || scene != 3 {
		t.Fatalf("scene = %d, %v", scene, err)
	}

	for _, c := range []struct {
		name, username, ticket, message string
		scene                           uint32
	}{
		{"empty username", "", "ticket", "", 3},
		{"ordinary username", "bad@name", "ticket", "", 3},
		{"empty ticket", "alice", "", "", 3},
		{"control ticket", "alice", "bad\x01ticket", "", 3},
		{"long message", "alice", "ticket", strings.Repeat("a", maxFriendMessageBytes+1), 3},
		{"zero scene", "alice", "ticket", "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := FriendAddRequest(profile, 42, c.username, c.ticket, c.message, c.scene); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
}

func TestAcceptFriendRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := AcceptFriendRequest(profile, 42, "alice", "ticket", 3)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	if operation, _ := protobuf.Scalar(fields, 2); operation != 3 {
		t.Fatalf("operation = %d", operation)
	}
	rawUser, err := protobuf.Data(fields, 4)
	if err != nil {
		t.Fatal(err)
	}
	user, err := protobuf.Decode(rawUser)
	if err != nil {
		t.Fatal(err)
	}
	if username, _ := protobuf.Data(user, 1); string(username) != "alice" {
		t.Fatalf("username = %q", username)
	}
	if ticket, _ := protobuf.Data(user, 3); string(ticket) != "ticket" {
		t.Fatalf("ticket = %q", ticket)
	}
	if value, err := protobuf.Optional(user, 2); err != nil {
		t.Fatal(err)
	} else if value != nil {
		t.Fatal("accept request carried send-ticket field")
	}
	if message, present, err := protobuf.OptionalData(fields, 5); err != nil || !present || len(message) != 0 {
		t.Fatalf("message = %q, %t, %v", message, present, err)
	}
	if _, err := AcceptFriendRequest(profile, 42, "alice", "", 3); err == nil {
		t.Fatal("empty ticket accepted")
	}
	if _, err := AcceptFriendRequest(profile, 42, "alice", "ticket", 0); err == nil {
		t.Fatal("zero scene accepted")
	}
}

func TestDecodeFriendAdd(t *testing.T) {
	if err := DecodeFriendAdd(mustMessage(t, protobuf.Bytes(1, baseCode(0)))); err != nil {
		t.Fatal(err)
	}
	err := DecodeFriendAdd(mustMessage(t, protobuf.Bytes(1, baseCode(7))))
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 7 {
		t.Fatalf("rejection = %v", err)
	}
	if err := DecodeFriendAdd(mustMessage(t, protobuf.Uint(1, 0))); err == nil {
		t.Fatal("malformed reply accepted")
	}
}
