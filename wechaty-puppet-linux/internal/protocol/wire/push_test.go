package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func TestHeartbeatRequest(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := HeartbeatRequest(profile, 42, []byte{1, 2})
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
	if timestamp, err := protobuf.Scalar(fields, 2); err != nil || timestamp == 0 {
		t.Fatalf("timestamp = %d, %v", timestamp, err)
	}
	cursorRaw, err := protobuf.Data(fields, 3)
	if err != nil {
		t.Fatal(err)
	}
	cursor, err := protobuf.Unbuffer(cursorRaw)
	if err != nil || !bytes.Equal(cursor, []byte{1, 2}) {
		t.Fatalf("cursor = %x, %v", cursor, err)
	}
	if _, err := HeartbeatRequest(profile, 42, make([]byte, 65537)); err == nil {
		t.Fatal("oversized cursor accepted")
	}
}

func TestDecodeHeartbeat(t *testing.T) {
	accepted, err := DecodeHeartbeat(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 30),
		protobuf.Uint(3, 7),
	))
	if err != nil || accepted.NextInterval != 30 || accepted.Selector != 7 {
		t.Fatalf("heartbeat = %+v, %v", accepted, err)
	}
	var rejected *ServiceRejected
	if _, err := DecodeHeartbeat(mustMessage(t,
		protobuf.Bytes(1, baseCode(5)),
		protobuf.Uint(2, 30),
		protobuf.Uint(3, 7),
	)); !errors.As(err, &rejected) || rejected.Service != "heartbeat" || rejected.Code != 5 {
		t.Fatalf("rejection = %v", err)
	}
	if _, err := DecodeHeartbeat(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1<<32),
		protobuf.Uint(3, 7),
	)); err == nil {
		t.Fatal("wide interval accepted")
	}
}

func TestDecodePushNotificationSelector(t *testing.T) {
	payload := make([]byte, 4)
	binary.BigEndian.PutUint32(payload, 5)
	notification, ok, err := DecodePushNotification(PushCommandSelector, 0, payload)
	if err != nil || !ok || notification.Selector != 5 || notification.Command != PushCommandSelector {
		t.Fatalf("notification = %+v, %t, %v", notification, ok, err)
	}
	binary.BigEndian.PutUint32(payload, 8)
	if _, ok, err := DecodePushNotification(PushCommandSelector, 0, payload); err != nil || ok {
		t.Fatalf("irrelevant selector = %t, %v", ok, err)
	}
	if _, _, err := DecodePushNotification(PushCommandSelector, 0, payload[:3]); err == nil {
		t.Fatal("short selector accepted")
	}
	if _, ok, err := DecodePushNotification(PushCommandSelector, 1, payload); err != nil || ok {
		t.Fatalf("sequenced packet = %t, %v", ok, err)
	}
}

func TestDecodePushNotificationContactHint(t *testing.T) {
	selectors := mustMessage(t, protobuf.Uint(1, uint64(ContactSyncSelector)))
	notice := mustMessage(t, protobuf.Uint(1, ContactReliableBiz), protobuf.Bytes(2, selectors))
	payload := mustMessage(t, protobuf.Uint(2, 11), protobuf.Bytes(3, notice))
	notification, ok, err := DecodePushNotification(PushCommandContactHint, 0, payload)
	if err != nil || !ok || notification.Selector != ContactSyncSelector {
		t.Fatalf("contact hint = %+v, %t, %v", notification, ok, err)
	}

	// Combined bitmask with biz 11 and another biz bit must still trigger and echo notify sequence.
	combined := mustMessage(t,
		protobuf.Uint(2, 11),
		protobuf.Bytes(3, mustMessage(t,
			protobuf.Uint(1, ContactReliableBiz|(1<<12)),
			protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 42))),
		)),
	)
	notification, ok, err = DecodePushNotification(PushCommandContactHint, 0, combined)
	if err != nil || !ok || notification.Selector != 42 {
		t.Fatalf("combined contact hint = %+v, %t, %v", notification, ok, err)
	}

	// Missing notify sequence defaults selector to 0 rather than dropping the biz-11 notice.
	noSeq := mustMessage(t,
		protobuf.Uint(2, 11),
		protobuf.Bytes(3, mustMessage(t, protobuf.Uint(1, ContactReliableBiz))),
	)
	notification, ok, err = DecodePushNotification(PushCommandContactHint, 0, noSeq)
	if err != nil || !ok || notification.Selector != 0 {
		t.Fatalf("no-seq contact hint = %+v, %t, %v", notification, ok, err)
	}

	otherKind := mustMessage(t, protobuf.Uint(2, 10), protobuf.Bytes(3, notice))
	if _, ok, err := DecodePushNotification(PushCommandContactHint, 0, otherKind); err != nil || ok {
		t.Fatalf("other kind = %t, %v", ok, err)
	}
	otherBiz := mustMessage(t,
		protobuf.Uint(2, 11),
		protobuf.Bytes(3, mustMessage(t, protobuf.Uint(1, 1<<12), protobuf.Bytes(2, selectors))),
	)
	if _, ok, err := DecodePushNotification(PushCommandContactHint, 0, otherBiz); err != nil || ok {
		t.Fatalf("non-biz-11 contact hint = %t, %v", ok, err)
	}
	if _, _, err := DecodePushNotification(PushCommandContactHint, 0, []byte{0xff}); err == nil {
		t.Fatal("malformed contact hint accepted")
	}
	if _, ok, err := DecodePushNotification(999, 0, nil); err != nil || ok {
		t.Fatalf("unknown command = %t, %v", ok, err)
	}
}
