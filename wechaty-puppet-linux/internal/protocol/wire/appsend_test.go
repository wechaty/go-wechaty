package wire

import (
	"bytes"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestAppSendRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := AppSendRequest(profile, 42, "self", "alice", "<appmsg/>", "client-1", 1700000000)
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
	appRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		t.Fatal(err)
	}
	app, err := protobuf.Decode(appRaw)
	if err != nil {
		t.Fatal(err)
	}
	if own, _ := protobuf.Data(app, 1); string(own) != "self" {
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
	if created, _ := protobuf.Scalar(app, 7); created != 1700000000 {
		t.Fatalf("created = %d", created)
	}
	if client, _ := protobuf.Data(app, 8); string(client) != "client-1" {
		t.Fatalf("client = %q", client)
	}
	if version, err := protobuf.Scalar(app, 10); err != nil || version != 1 {
		t.Fatalf("app field 10 = %d, %v", version, err)
	}
	for _, number := range []uint32{2, 13, 14, 15} {
		value, present, err := protobuf.OptionalData(app, number)
		if err != nil || !present || len(value) != 0 {
			t.Fatalf("app field %d = %q, %t, %v", number, value, present, err)
		}
	}
	if status, err := protobuf.Scalar(app, 3); err != nil || status != 0 {
		t.Fatalf("app field 3 = %d, %v", status, err)
	}
	for _, number := range []uint32{9, 10, 11} {
		if _, err := protobuf.Scalar(fields, number); err != nil {
			t.Fatalf("outer field %d: %v", number, err)
		}
	}
	if _, err := AppSendRequest(profile, 42, "self", "alice", "<appmsg/>", "client-1", 0); err == nil {
		t.Fatal("zero timestamp accepted")
	}
	if _, err := AppSendRequest(profile, 42, "", "alice", "<appmsg/>", "client-1", 1); err == nil {
		t.Fatal("empty own username accepted")
	}
	if _, err := AppSendRequest(profile, 42, "self", "", "<appmsg/>", "client-1", 1); err == nil {
		t.Fatal("empty destination accepted")
	}
	if _, err := AppSendRequest(profile, 42, "self", "alice", "", "client-1", 1); err == nil {
		t.Fatal("empty content accepted")
	}
}

func TestFileSendRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	digest := strings.Repeat("AB", 16)
	request, err := FileSendRequest(profile, 42, "self", "alice", "<appmsg/>", "client-1", digest, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	if value, _ := protobuf.Data(fields, 5); string(value) != strings.ToLower(digest) {
		t.Fatalf("outer MD5 = %q", value)
	}
	appRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		t.Fatal(err)
	}
	app, err := protobuf.Decode(appRaw)
	if err != nil {
		t.Fatal(err)
	}
	if appType, _ := protobuf.Scalar(app, 5); appType != 6 {
		t.Fatalf("app type = %d", appType)
	}
	if _, err := FileSendRequest(profile, 42, "self", "alice", "<appmsg/>", "client", "not-md5", 1); err == nil {
		t.Fatal("invalid MD5 accepted")
	}
	longDestination := strings.Repeat("a", 512)
	if _, err := FileSendRequest(profile, 42, "self", longDestination, "<appmsg/>", "client", digest, 1); err != nil {
		t.Fatalf("512-byte destination = %v", err)
	}
	if _, err := FileSendRequest(profile, 42, "self", longDestination+"a", "<appmsg/>", "client", digest, 1); err == nil {
		t.Fatal("513-byte destination accepted")
	}
	if _, err := AppSendRequest(profile, 42, "self", longDestination, "<appmsg/>", "client", 1); err == nil {
		t.Fatal("app send accepted a 512-byte destination")
	}
}

func TestDecodeAppSend(t *testing.T) {
	accepted, err := DecodeAppSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(5, 1),
		protobuf.Uint(7, 2),
		protobuf.Uint(9, 999),
		protobuf.Bytes(6, []byte("client-1")),
	), "client-1")
	if err != nil || !accepted.Accepted || accepted.ServerMessageID == nil ||
		*accepted.ServerMessageID != "999" || !accepted.ClientIDMatches {
		t.Fatalf("accepted = %+v, %v", accepted, err)
	}
	rejected, err := DecodeAppSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(7)),
	), "client-1")
	if err != nil || rejected.Accepted || rejected.ServiceCode != 7 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	if _, err := DecodeAppSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(5, 1),
		protobuf.Uint(7, 2),
	), "client-1"); err == nil {
		t.Fatal("accepted response without server ID")
	}
	if _, err := DecodeAppSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(7, 2),
		protobuf.Uint(9, 999),
	), "client-1"); err == nil {
		t.Fatal("missing required status accepted")
	}
	if _, err := DecodeAppSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(5, 1),
		protobuf.Uint(7, 2),
		protobuf.Uint(9, 999),
		protobuf.Bytes(2, []byte{0xff}),
	), "client-1"); err == nil {
		t.Fatal("invalid correlation text accepted")
	}
	unmatched, err := DecodeAppSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(5, 1),
		protobuf.Uint(7, 2),
		protobuf.Uint(9, 999),
		protobuf.Bytes(2, []byte("other")),
	), "client-1")
	if err != nil || unmatched.ClientIDMatches {
		t.Fatalf("unmatched = %+v, %v", unmatched, err)
	}
	if !bytes.Equal([]byte(*unmatched.ServerMessageID), []byte("999")) {
		t.Fatalf("server ID = %q", *unmatched.ServerMessageID)
	}
}
