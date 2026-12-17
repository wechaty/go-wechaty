package wire

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func contactTestRaw(t *testing.T, remark string, controlID uint32) []byte {
	t.Helper()
	control := mustMessage(t, protobuf.Uint(1, 1), protobuf.Uint(2, 12), protobuf.Uint(3, 1),
		protobuf.Bytes(4, protobuf.Uint(1, uint64(controlID))))
	return mustMessage(t,
		protobuf.Bytes(1, protobuf.Bytes(1, []byte("peer"))),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte("Peer"))),
		protobuf.Bytes(3, protobuf.Bytes(1, []byte("P"))),
		protobuf.Bytes(4, protobuf.Bytes(1, []byte("peer"))),
		protobuf.Uint(5, 0),
		protobuf.Bytes(6, protobuf.Buffer(nil)),
		protobuf.Uint(7, math.MaxUint32),
		protobuf.Uint(8, 0x803),
		protobuf.Uint(9, 0),
		protobuf.Bytes(10, protobuf.Bytes(1, []byte(remark))),
		protobuf.Bytes(11, protobuf.Bytes(1, []byte("old"))),
		protobuf.Bytes(12, protobuf.Bytes(1, []byte("old"))),
		protobuf.Uint(13, 0),
		protobuf.Uint(14, 0),
		protobuf.Bytes(123, []byte("preserve unknown")),
		protobuf.Bytes(89, mustMessage(t, protobuf.Uint(1, 1), protobuf.Bytes(2, control))),
	)
}

func contactTestText(t *testing.T, fields []protobuf.Field, number uint32) string {
	t.Helper()
	raw, err := protobuf.Data(fields, number)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := protobuf.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	value, _, err := protobuf.OptionalData(nested, 1)
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func TestContactLookup(t *testing.T) {
	profile := &DeviceProfile{
		DeviceID:      []byte("0123456789abcdef"),
		DeviceType:    "UnifiedPCLinux x86_64",
		ClientVersion: NativeClientVersion,
	}
	request, err := ContactLookupRequest(profile, 42, "peer")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := protobuf.Data(fields, 3)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := protobuf.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if username, _ := protobuf.Data(nested, 1); string(username) != "peer" {
		t.Fatalf("username = %q", username)
	}
	if count, _ := protobuf.Scalar(fields, 2); count != 1 {
		t.Fatalf("count = %d", count)
	}
	if value, _ := protobuf.Scalar(fields, 4); value != 0 {
		t.Fatalf("field 4 = %d", value)
	}

	recordRaw := contactTestRaw(t, "Old name", 10)
	record, err := DecodeContactLookup(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, recordRaw),
		protobuf.Uint(4, 0),
	), "peer")
	if err != nil || record.Username != "peer" || record.Remark != "Old name" || len(record.Raw) == 0 {
		t.Fatalf("record = %+v, %v", record, err)
	}
	unavailableSlot := mustMessage(t, protobuf.Bytes(1, []byte{}))
	if _, err := DecodeContactLookup(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, unavailableSlot),
		protobuf.Uint(4, 1),
	), "peer"); !errors.Is(err, ErrContactUnavailable) {
		t.Fatalf("unavailable = %v", err)
	}
	if _, err := DecodeContactLookup(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, recordRaw),
	), "other"); err == nil {
		t.Fatal("unexpected identity accepted")
	}
	if _, err := DecodeContactLookup(mustMessage(t,
		protobuf.Bytes(1, baseCode(0)),
		protobuf.Uint(2, 2),
	), "peer"); err == nil {
		t.Fatal("count mismatch accepted")
	}
	_, err = DecodeContactLookup(mustMessage(t, protobuf.Bytes(1, baseCode(7))), "peer")
	var rejected *ServiceRejected
	if !errors.As(err, &rejected) || rejected.Code != 7 {
		t.Fatalf("rejection = %v", err)
	}
}

func TestContactRemarkRequest(t *testing.T) {
	record := ContactRecord{Username: "peer", Raw: contactTestRaw(t, "Old name", 10)}
	request, err := ContactRemarkRequest(record, "新名字")
	if err != nil {
		t.Fatal(err)
	}
	opcode, payload := roomOplogPayload(t, request)
	if opcode != 2 {
		t.Fatalf("opcode = %d", opcode)
	}
	fields, err := protobuf.Decode(payload)
	if err != nil {
		t.Fatal(err)
	}
	if remark := contactTestText(t, fields, 10); remark != "新名字" {
		t.Fatalf("remark = %q", remark)
	}
	if remark := contactTestText(t, fields, 11); remark != "" {
		t.Fatalf("field 11 = %q", remark)
	}
	if remark := contactTestText(t, fields, 12); remark != "" {
		t.Fatalf("field 12 = %q", remark)
	}
	before, err := protobuf.Decode(record.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if unknown, _ := protobuf.Data(fields, 123); string(unknown) != "preserve unknown" {
		t.Fatalf("unknown = %q", unknown)
	}
	if flag, _ := protobuf.Scalar(fields, 8); flag != 0x803 {
		t.Fatalf("flag = %d", flag)
	}
	if len(fields) != len(before) {
		t.Fatalf("field count = %d, want %d", len(fields), len(before))
	}
	for i := range before {
		if fields[i].Number != before[i].Number {
			t.Fatalf("field order changed at %d", i)
		}
	}
	empty, err := ContactRemarkRequest(record, "")
	if err != nil {
		t.Fatal(err)
	}
	opcode, payload = roomOplogPayload(t, empty)
	if opcode != 2 {
		t.Fatalf("empty opcode = %d", opcode)
	}
	fields, err = protobuf.Decode(payload)
	if err != nil {
		t.Fatal(err)
	}
	if remark := contactTestText(t, fields, 10); remark != "" {
		t.Fatalf("empty remark = %q", remark)
	}

	for _, bad := range []string{" padded", "line\nbreak", strings.Repeat("x", maxContactRemarkBytes+1)} {
		if _, err := ContactRemarkRequest(record, bad); err == nil {
			t.Fatalf("remark %q accepted", bad)
		}
	}
	group := record
	group.Username = "room@chatroom"
	if _, err := ContactRemarkRequest(group, "x"); err == nil {
		t.Fatal("group remark accepted")
	}
	missing := ContactRecord{Username: "peer", Raw: mustMessage(t,
		protobuf.Bytes(1, protobuf.Bytes(1, []byte("peer"))),
		protobuf.Uint(7, math.MaxUint32),
	)}
	if _, err := ContactRemarkRequest(missing, "x"); err == nil {
		t.Fatal("partial contact accepted")
	}
	controlled := ContactRecord{Username: "peer", Raw: contactTestRaw(t, "Old", 8)}
	if _, err := ContactRemarkRequest(controlled, "x"); err == nil {
		t.Fatal("controlled contact flags accepted")
	}
}
