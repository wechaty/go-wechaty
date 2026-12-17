package wire

import (
	"encoding/binary"
	"encoding/json"
	"net/netip"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestLANUploadAndReplyFrame(t *testing.T) {
	dev, err := NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	var rnd [16]byte
	for i := range rnd {
		rnd[i] = byte(i + 1)
	}
	req, err := LANUploadRequest(dev, []byte("uuid-123"), []netip.Addr{netip.MustParseAddr("192.168.1.50")}, 8050, rnd)
	if err != nil {
		t.Fatalf("LANUploadRequest: %v", err)
	}
	fields, err := protobuf.Decode(req)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if id, err := protobuf.Data(fields, 3); err != nil || string(id) != "uuid-123" {
		t.Fatalf("field 3 = %q, err=%v", id, err)
	}

	// Reject IPv6 addresses
	if _, err := LANUploadRequest(dev, []byte("uuid-123"), []netip.Addr{netip.MustParseAddr("::1")}, 8050, rnd); err == nil {
		t.Fatal("expected IPv6 rejection")
	}

	baseOK, _ := protobuf.Message(protobuf.Uint(1, 0))
	respBytes, _ := protobuf.Message(protobuf.Bytes(1, baseOK), protobuf.Bytes(2, []byte("lan-tok-xyz")))
	token, err := DecodeLANUploadResponse(respBytes)
	if err != nil || string(token) != "lan-tok-xyz" {
		t.Fatalf("DecodeLANUploadResponse = %q, err=%v", token, err)
	}

	frame, err := EncodeLANReplyFrame(token)
	if err != nil {
		t.Fatalf("EncodeLANReplyFrame: %v", err)
	}
	if int(binary.BigEndian.Uint32(frame[:4])) != len(frame) {
		t.Fatalf("length prefix %d != len %d", binary.BigEndian.Uint32(frame[:4]), len(frame))
	}
	var parsed map[string]string
	if err := json.Unmarshal(frame[4:], &parsed); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if parsed["scene"] != "xwechat" || parsed["token"] != "lan-tok-xyz" {
		t.Fatalf("parsed frame = %+v", parsed)
	}
}
