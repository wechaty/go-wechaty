package wire

import (
	"math"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestRecallRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := RecallRequest(profile, 42, "synthetic_user", "synthetic_peer",
		"18446744073709551615", math.MaxUint32, 1800000000)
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
	if client, _ := protobuf.Data(fields, 2); string(client) != "synthetic_peer_1800000000_4294967295" {
		t.Fatalf("client ID = %q", client)
	}
	if local, _ := protobuf.Scalar(fields, 3); local != math.MaxUint32 {
		t.Fatalf("local ID = %d", local)
	}
	if created, _ := protobuf.Scalar(fields, 4); created != 1800000000 {
		t.Fatalf("created = %d", created)
	}
	if _, err := protobuf.Scalar(fields, 5); err != nil {
		t.Fatal(err)
	}
	if own, _ := protobuf.Data(fields, 6); string(own) != "synthetic_user" {
		t.Fatalf("own = %q", own)
	}
	if peer, _ := protobuf.Data(fields, 7); string(peer) != "synthetic_peer" {
		t.Fatalf("peer = %q", peer)
	}
	if _, err := protobuf.Scalar(fields, 8); err != nil {
		t.Fatal(err)
	}
	if server, _ := protobuf.Scalar(fields, 9); server != math.MaxUint64 {
		t.Fatalf("server = %d", server)
	}

	if _, err := RecallRequest(profile, 42, "synthetic_user", "peer", "0", 1, 1); err == nil {
		t.Fatal("zero server ID accepted")
	}
	for _, server := range []string{"", "01", "-1", "+1", " 1", "18446744073709551616"} {
		if _, err := RecallRequest(profile, 42, "synthetic_user", "peer", server, 1, 1); err == nil {
			t.Fatalf("server ID %q accepted", server)
		}
	}
	for _, source := range []struct {
		local, created uint32
	}{
		{0, 1},
		{1, 0},
	} {
		if _, err := RecallRequest(profile, 42, "synthetic_user", "peer", "1", source.local, source.created); err == nil {
			t.Fatal("zero recall source accepted")
		}
	}
	for _, identity := range []struct {
		own, peer string
	}{
		{"", "peer"},
		{"bad\nuser", "peer"},
		{"user", ""},
		{"user", "bad\npeer"},
	} {
		if _, err := RecallRequest(profile, 42, identity.own, identity.peer, "1", 1, 1); err == nil {
			t.Fatalf("identity %+v accepted", identity)
		}
	}
}

func TestDecodeRecall(t *testing.T) {
	accepted, err := DecodeRecall(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(2, []byte("reply")),
		protobuf.Bytes(3, []byte("ignored")),
	))
	if err != nil || !accepted.Accepted || accepted.ServiceCode != 0 {
		t.Fatalf("accepted = %+v, %v", accepted, err)
	}
	rejected, err := DecodeRecall(mustMessage(t,
		protobuf.Bytes(1, baseCode(^uint64(12))),
	))
	if err != nil || rejected.Accepted || rejected.ServiceCode != -13 {
		t.Fatalf("rejected = %+v, %v", rejected, err)
	}
	if _, err := DecodeRecall(mustMessage(t, protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1))); err == nil {
		t.Fatal("invalid optional text accepted")
	}
	if _, err := DecodeRecall(mustMessage(t,
		protobuf.Bytes(1, baseCode(uint64(math.MaxUint32)+1)),
	)); err == nil {
		t.Fatal("lossy response status accepted")
	}
	if _, err := DecodeRecall(mustMessage(t, protobuf.Uint(1, 0))); err == nil {
		t.Fatal("non-bytes base response accepted")
	}
	if _, err := DecodeRecall(mustMessage(t, protobuf.Bytes(1, baseCode(0)),
		protobuf.Bytes(1, baseCode(0)))); err == nil {
		t.Fatal("duplicate base response accepted")
	}
	if _, err := DecodeRecall(mustMessage(t, protobuf.Bytes(1, []byte{}))); err == nil {
		t.Fatal("missing status accepted")
	}
}
