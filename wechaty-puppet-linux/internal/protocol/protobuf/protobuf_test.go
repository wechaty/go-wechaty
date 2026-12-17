package protobuf

import (
	"bytes"
	"testing"
)

func TestUintAndUnknownFields(t *testing.T) {
	input, err := Message(
		Uint(1, ^uint64(0)),
		Bytes(900, []byte("unknown")),
		Uint(1, 7),
	)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := Decode(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 3 {
		t.Fatalf("fields = %d, want 3", len(fields))
	}
	if fields[0].Value.Type != VarintValue || fields[0].Value.Varint != ^uint64(0) {
		t.Fatalf("u64 field = %+v", fields[0].Value)
	}
	if _, err := Scalar(fields, 1); err == nil {
		t.Fatal("ambiguous scalar accepted")
	}
}

func TestMalformedRejected(t *testing.T) {
	cases := [][]byte{
		{0},
		{8, 255},
		{10, 3, 0},
		{8, 255, 255, 255, 255, 255, 255, 255, 255, 255, 2},
		{11},
	}
	for _, input := range cases {
		if _, err := Decode(input); err == nil {
			t.Fatalf("accepted malformed %x", input)
		}
	}
}

func TestBufferRoundTrip(t *testing.T) {
	raw := []byte("synthetic buffer")
	got, err := Unbuffer(Buffer(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("buffer = %q", got)
	}
	bad := Buffer(raw)
	bad[1]++ // declared length no longer matches the bytes
	if _, err := Unbuffer(bad); err == nil {
		t.Fatal("length mismatch accepted")
	}
}

func TestBaseCode(t *testing.T) {
	want := int32(-301)
	base := Uint(1, uint64(uint32(want)))
	input := Bytes(1, base)
	fields, err := Decode(input)
	if err != nil {
		t.Fatal(err)
	}
	code, err := BaseCode(fields)
	if err != nil {
		t.Fatal(err)
	}
	if code != want {
		t.Fatalf("code = %d", code)
	}
}

func TestFixedWidthFields(t *testing.T) {
	tag64 := Varint(1*8 + 1)
	tag32 := Varint(2*8 + 5)
	input := append(tag64, bytes.Repeat([]byte{0xab}, 8)...)
	input = append(input, tag32...)
	input = append(input, bytes.Repeat([]byte{0xcd}, 4)...)
	fields, err := Decode(input)
	if err != nil {
		t.Fatal(err)
	}
	if fields[0].Value.Type != Fixed64Value || fields[0].Value.Fixed64[0] != 0xab {
		t.Fatalf("fixed64 = %+v", fields[0].Value)
	}
	if fields[1].Value.Type != Fixed32Value || fields[1].Value.Fixed32[0] != 0xcd {
		t.Fatalf("fixed32 = %+v", fields[1].Value)
	}
}
