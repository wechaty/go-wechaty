package wire

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestClientMessageIDVectors(t *testing.T) {
	cases := []struct {
		data []byte
		want uint32
	}{
		{[]byte{}, 0},
		{[]byte("a"), 291415938},
		{[]byte("abc"), 3535673738},
		{[]byte("native_test_0123456789"), 483784200},
		{[]byte{255}, 0},
		{[]byte{1, 2, 255}, 2571803832},
		{func() []byte {
			b := make([]byte, 256)
			for i := range b {
				b[i] = byte(i)
			}
			return b
		}(), 3840866583},
	}
	for _, c := range cases {
		if got := ClientMessageID(c.data); got != c.want {
			t.Fatalf("ClientMessageID(%x) = %d, want %d", c.data, got, c.want)
		}
	}
}

func TestTextSendRequestVector(t *testing.T) {
	request, err := TextSendRequest("r", "x", 1, 2, "<msgsource/>")
	if err != nil {
		t.Fatal(err)
	}
	const want = "0801121c0a030a0172120178180120012802320c3c6d7367736f757263652f3e"
	if hex.EncodeToString(request) != want {
		t.Fatalf("request = %s", hex.EncodeToString(request))
	}
	plain, err := TextSendRequest("r", "x", 1, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	withoutSource, err := TextSendRequest("r", "x", 1, 2, "")
	if err != nil || !bytes.Equal(plain, withoutSource) {
		t.Fatal("empty source changed request")
	}
	if _, err := TextSendRequest("r", "x", 0, 2, ""); err == nil {
		t.Fatal("zero timestamp accepted")
	}
	if _, err := TextSendRequest("r", "x", 1, 0, ""); err == nil {
		t.Fatal("zero client ID accepted")
	}
}

func TestLogoutRequestVector(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := LogoutRequest(profile, 42)
	if err != nil {
		t.Fatal(err)
	}
	const want = "0a3b0a0100102a1a1030313233343536373839616263646566209abad093ffffffffff012a15556e696669656450434c696e7578207838365f36343000"
	if hex.EncodeToString(request) != want {
		t.Fatalf("request = %s", hex.EncodeToString(request))
	}
	if _, err := LogoutRequest(profile, 0); err == nil {
		t.Fatal("zero account accepted")
	}
	if _, err := LogoutRequest(nil, 42); err == nil {
		t.Fatal("nil profile accepted")
	}
}

func TestDecodeLogout(t *testing.T) {
	accepted, err := DecodeLogout(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
	))
	if err != nil {
		t.Fatal(err)
	}
	if !accepted.Accepted || accepted.ServiceCode != 0 {
		t.Fatalf("accepted = %+v", accepted)
	}

	rejected, err := DecodeLogout(mustMessage(t,
		protobuf.Bytes(1, baseCode(^uint64(12))),
	))
	if err != nil {
		t.Fatal(err)
	}
	if rejected.Accepted || rejected.ServiceCode != -13 {
		t.Fatalf("rejected = %+v", rejected)
	}

	for name, input := range map[string][]byte{
		"empty":        nil,
		"missing base": mustMessage(t, protobuf.Uint(2, 1)),
		"duplicate":    mustMessage(t, protobuf.Bytes(1, baseCode(0)), protobuf.Bytes(1, baseCode(0))),
		"wide status":  mustMessage(t, protobuf.Bytes(1, baseCode(1<<32))),
	} {
		if _, err := DecodeLogout(input); err == nil {
			t.Fatalf("%s response accepted", name)
		}
	}
}

func TestDecodeTextSend(t *testing.T) {
	item := mustMessage(t,
		protobuf.Uint(1, 0),
		protobuf.Bytes(2, mustMessage(t, protobuf.Bytes(1, []byte("r")))),
		protobuf.Uint(3, 0),
		protobuf.Uint(4, 2),
		protobuf.Uint(5, 0),
		protobuf.Uint(6, 0),
		protobuf.Uint(7, 0),
		protobuf.Uint(8, 999),
	)
	response := mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, item),
	)
	result, err := DecodeTextSend(response, "r", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Accepted || result.ItemCode == nil || *result.ItemCode != 0 ||
		result.ServerMessageID == nil || *result.ServerMessageID != "999" ||
		!result.ReturnedDestinationMatches || !result.ReturnedClientIDMatches {
		t.Fatalf("result = %+v", result)
	}

	rejectedItem := mustMessage(t,
		protobuf.Uint(1, 5),
		protobuf.Bytes(2, mustMessage(t, protobuf.Bytes(1, []byte("r")))),
		protobuf.Uint(3, 0),
		protobuf.Uint(4, 2),
		protobuf.Uint(5, 0),
		protobuf.Uint(6, 0),
		protobuf.Uint(7, 0),
	)
	rejected, err := DecodeTextSend(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, rejectedItem),
	), "r", 2)
	if err != nil {
		t.Fatal(err)
	}
	if rejected.Accepted || rejected.ItemCode == nil || *rejected.ItemCode != 5 || rejected.ServerMessageID != nil {
		t.Fatalf("rejected = %+v", rejected)
	}

	outer, err := DecodeTextSend(mustMessage(t, protobuf.Bytes(1, baseCode(7))), "r", 2)
	if err != nil {
		t.Fatal(err)
	}
	if outer.Accepted || outer.OuterCode != 7 || outer.ItemCode != nil {
		t.Fatalf("outer = %+v", outer)
	}
}

func TestSyncRequestShape(t *testing.T) {
	request, err := SyncRequest([]byte{0}, "synthetic-device", 6)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	if scene, _ := protobuf.Scalar(fields, 4); scene != 6 {
		t.Fatalf("scene = %d", scene)
	}
	if device, _ := protobuf.Data(fields, 5); string(device) != "synthetic-device" {
		t.Fatalf("device = %q", device)
	}
	cursorRaw, _ := protobuf.Data(fields, 3)
	cursor, err := protobuf.Unbuffer(cursorRaw)
	if err != nil || !bytes.Equal(cursor, []byte{0}) {
		t.Fatalf("cursor = %x, %v", cursor, err)
	}
	if _, err := SyncRequest(nil, "device", 6); err == nil {
		t.Fatal("empty cursor accepted")
	}
}

func cursorMessage(t *testing.T, key, value uint32) []byte {
	t.Helper()
	entry := mustMessage(t,
		protobuf.Uint(1, uint64(key)),
		protobuf.Uint(2, uint64(value)),
	)
	return mustMessage(t,
		protobuf.Uint(1, 1),
		protobuf.Bytes(2, entry),
	)
}

func TestApplyCursor(t *testing.T) {
	prior := cursorMessage(t, 1, 9)
	incoming := cursorMessage(t, 1, 2)
	merged, err := ApplyCursor(prior, incoming, 0)
	if err != nil {
		t.Fatal(err)
	}
	pairs, err := decodeCursor(merged)
	if err != nil || len(pairs) != 1 || pairs[0].value != 9 {
		t.Fatalf("merged = %+v, %v", pairs, err)
	}
	replaced, err := ApplyCursor(prior, incoming, -2006)
	if err != nil || !bytes.Equal(replaced, incoming) {
		t.Fatalf("replaced = %x, %v", replaced, err)
	}
	if _, err := ApplyCursor(prior, incoming, 3); err == nil {
		t.Fatal("bad sync code accepted")
	}
}

func TestDecodeSync(t *testing.T) {
	payloadA := []byte("command-a")
	payloadB := []byte("command-b")
	commands := mustMessage(t,
		protobuf.Uint(1, 2),
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 5), protobuf.Bytes(2, protobuf.Buffer(payloadA)))),
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 2), protobuf.Bytes(2, protobuf.Buffer(payloadB)))),
	)
	incoming := cursorMessage(t, 1, 2)
	prior := cursorMessage(t, 1, 9)
	response := mustMessage(t,
		protobuf.Uint(1, 0),
		protobuf.Bytes(2, commands),
		protobuf.Uint(3, 1),
		protobuf.Bytes(4, protobuf.Buffer(incoming)),
	)
	batch, err := DecodeSync(response, prior)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Code != 0 || batch.Flags != 1 || !batch.Continuation || len(batch.Commands) != 2 {
		t.Fatalf("batch = %+v", batch)
	}
	if batch.Commands[0].ID != 5 || !bytes.Equal(batch.Commands[0].Payload, payloadA) {
		t.Fatalf("command A = %+v", batch.Commands[0])
	}
	if batch.Commands[1].ID != 2 || !bytes.Equal(batch.Commands[1].Payload, payloadB) {
		t.Fatalf("command B = %+v", batch.Commands[1])
	}
	pairs, err := decodeCursor(batch.Cursor)
	if err != nil || len(pairs) != 1 || pairs[0].value != 9 {
		t.Fatalf("cursor = %+v, %v", pairs, err)
	}
	if _, err := DecodeSync(mustMessage(t, protobuf.Uint(1, 7)), nil); err == nil {
		t.Fatal("rejected sync accepted")
	}
}

func TestDecodeAddMessage(t *testing.T) {
	payload := mustMessage(t,
		protobuf.Uint(1, 7),
		protobuf.Bytes(2, mustMessage(t, protobuf.Bytes(1, []byte("room@chatroom")))),
		protobuf.Bytes(3, mustMessage(t, protobuf.Bytes(1, []byte("synthetic-self")))),
		protobuf.Uint(4, 1),
		protobuf.Bytes(5, mustMessage(t, protobuf.Bytes(1, []byte("synthetic content")))),
		protobuf.Uint(6, 123),
		protobuf.Uint(7, 456),
		protobuf.Bytes(8, protobuf.Buffer(nil)),
		protobuf.Uint(9, 999),
		protobuf.Bytes(10, []byte("<msgsource/>")),
		protobuf.Bytes(11, []byte{255, 0}),
		protobuf.Uint(12, ^uint64(0)),
		protobuf.Uint(13, 789),
	)
	message, err := DecodeAddMessage(payload, "synthetic-self")
	if err != nil {
		t.Fatal(err)
	}
	if message.Peer != "room@chatroom" || message.SenderID != nil || message.Outgoing {
		t.Fatalf("identity = %+v", message)
	}
	if message.ServerMessageID == nil || *message.ServerMessageID != "18446744073709551615" {
		t.Fatalf("server id = %+v", message.ServerMessageID)
	}
	if message.Numbered13 == nil || *message.Numbered13 != 789 || message.MessageType != 1 || message.CreatedAt != 999 {
		t.Fatalf("message = %+v", message)
	}
	if message.ContentText == nil || *message.ContentText != "synthetic content" || !bytes.Equal(message.Opaque11, []byte{255, 0}) {
		t.Fatalf("content = %+v", message)
	}
	if !bytes.Equal(message.Raw, payload) {
		t.Fatal("raw payload changed")
	}
	if _, err := DecodeAddMessage(payload, ""); err == nil {
		t.Fatal("empty own username accepted")
	}
	if _, err := DecodeAddMessage(mustMessage(t, protobuf.Uint(1, 1)), "self"); err == nil {
		t.Fatal("truncated AddMsg accepted")
	}
}
