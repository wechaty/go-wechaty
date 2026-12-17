// Package protobuf implements the bounded numbered protobuf subset used by
// the native WeChat protocol. Unknown fields and full u64 values survive.
package protobuf

import (
	"errors"
	"fmt"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
)

// ValueType identifies the wire representation of a decoded field.
type ValueType uint8

const (
	// VarintValue is a base-128 varint.
	VarintValue ValueType = iota
	// Fixed64Value is eight bytes in little-endian order.
	Fixed64Value
	// BytesValue is a length-delimited byte string.
	BytesValue
	// Fixed32Value is four bytes in little-endian order.
	Fixed32Value
)

// Value is a decoded protobuf field value.
type Value struct {
	Type    ValueType
	Varint  uint64
	Fixed64 [8]byte
	Fixed32 [4]byte
	Bytes   []byte
}

// Field is one numbered protobuf field.
type Field struct {
	Number uint32
	Value  Value
}

// Varint encodes v.
func Varint(v uint64) []byte {
	out := make([]byte, 0, 10)
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v > 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			return out
		}
	}
}

// ReadVarint decodes a varint at *offset.
func ReadVarint(input []byte, offset *int) (uint64, error) {
	var out uint64
	for i := 0; i < 10; i++ {
		if *offset >= len(input) {
			return 0, errors.New("truncated varint")
		}
		b := input[*offset]
		*offset = *offset + 1
		if i == 9 && b > 1 {
			return 0, errors.New("varint overflow")
		}
		out |= uint64(b&0x7f) << (i * 7)
		if b&0x80 == 0 {
			return out, nil
		}
	}
	return 0, errors.New("unterminated varint")
}

func tag(number uint32, wire uint64) []byte {
	if number == 0 || number >= 1<<29 {
		panic("invalid protobuf field number")
	}
	return Varint(uint64(number)*8 + wire)
}

// Uint encodes a varint field.
func Uint(number uint32, value uint64) []byte {
	return append(tag(number, 0), Varint(value)...)
}

// Int32 encodes an int32 field as a sign-extended varint.
func Int32(number uint32, value int32) []byte {
	return Uint(number, uint64(int64(value)))
}

// Bytes encodes a length-delimited field.
func Bytes(number uint32, value []byte) []byte {
	out := tag(number, 2)
	out = append(out, Varint(uint64(len(value)))...)
	return append(out, value...)
}

// Message concatenates parts after checking the protocol message bound.
func Message(parts ...[]byte) ([]byte, error) {
	size := 0
	for _, p := range parts {
		if size > MaxMessageBytes-len(p) {
			return nil, errors.New("message too large")
		}
		size += len(p)
	}
	out := make([]byte, 0, size)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out, nil
}

// Buffer wraps value as the native length-prefixed buffer message.
func Buffer(value []byte) []byte {
	out := Uint(1, uint64(len(value)))
	return append(out, Bytes(2, value)...)
}

// MaxMessageBytes re-exports the shared protocol message bound.
const MaxMessageBytes = limits.MaxMessageBytes

// Decode parses a bounded protobuf message.
func Decode(input []byte) ([]Field, error) {
	if len(input) > MaxMessageBytes {
		return nil, errors.New("message too large")
	}
	offset := 0
	out := make([]Field, 0, 16)
	for offset < len(input) {
		if len(out) >= 65536 {
			return nil, errors.New("too many fields")
		}
		key, err := ReadVarint(input, &offset)
		if err != nil {
			return nil, err
		}
		number := key >> 3
		if number == 0 || number >= 1<<29 {
			return nil, errors.New("invalid field tag")
		}
		var value Value
		switch key & 7 {
		case 0:
			v, err := ReadVarint(input, &offset)
			if err != nil {
				return nil, err
			}
			value = Value{Type: VarintValue, Varint: v}
		case 1, 2, 5:
			var n int
			switch key & 7 {
			case 1:
				n = 8
			case 5:
				n = 4
			default:
				length, err := ReadVarint(input, &offset)
				if err != nil {
					return nil, err
				}
				if length > uint64(len(input)-offset) {
					return nil, errors.New("truncated field")
				}
				n = int(length)
			}
			if n < 0 || n > MaxMessageBytes || n > len(input)-offset {
				return nil, errors.New("truncated field")
			}
			raw := input[offset : offset+n]
			offset += n
			switch key & 7 {
			case 1:
				value = Value{Type: Fixed64Value}
				copy(value.Fixed64[:], raw)
			case 5:
				value = Value{Type: Fixed32Value}
				copy(value.Fixed32[:], raw)
			default:
				value = Value{Type: BytesValue, Bytes: append([]byte(nil), raw...)}
			}
		default:
			return nil, errors.New("unsupported wire type")
		}
		out = append(out, Field{Number: uint32(number), Value: value})
	}
	return out, nil
}

// Optional returns a field exactly once. Duplicate fields are ambiguous.
func Optional(fields []Field, number uint32) (*Value, error) {
	var found *Value
	for i := range fields {
		if fields[i].Number != number {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("ambiguous field %d", number)
		}
		found = &fields[i].Value
	}
	return found, nil
}

// Scalar returns a required varint field.
func Scalar(fields []Field, number uint32) (uint64, error) {
	v, err := Optional(fields, number)
	if err != nil {
		return 0, err
	}
	if v == nil || v.Type != VarintValue {
		return 0, fmt.Errorf("missing scalar field %d", number)
	}
	return v.Varint, nil
}

// Data returns a required bytes field.
func Data(fields []Field, number uint32) ([]byte, error) {
	v, err := Optional(fields, number)
	if err != nil {
		return nil, err
	}
	if v == nil || v.Type != BytesValue {
		return nil, fmt.Errorf("missing bytes field %d", number)
	}
	return v.Bytes, nil
}

// OptionalScalar returns an optional varint field.
func OptionalScalar(fields []Field, number uint32) (uint64, bool, error) {
	v, err := Optional(fields, number)
	if err != nil {
		return 0, false, err
	}
	if v == nil {
		return 0, false, nil
	}
	if v.Type != VarintValue {
		return 0, false, fmt.Errorf("invalid scalar field %d", number)
	}
	return v.Varint, true, nil
}

// OptionalData returns an optional bytes field.
func OptionalData(fields []Field, number uint32) ([]byte, bool, error) {
	v, err := Optional(fields, number)
	if err != nil {
		return nil, false, err
	}
	if v == nil {
		return nil, false, nil
	}
	if v.Type != BytesValue {
		return nil, false, fmt.Errorf("invalid bytes field %d", number)
	}
	return v.Bytes, true, nil
}

// Unbuffer parses the native length-prefixed buffer message and checks its
// declared length.
func Unbuffer(input []byte) ([]byte, error) {
	fields, err := Decode(input)
	if err != nil {
		return nil, err
	}
	raw, _, err := OptionalData(fields, 2)
	if err != nil {
		return nil, err
	}
	length, err := Scalar(fields, 1)
	if err != nil {
		return nil, err
	}
	if length != uint64(len(raw)) {
		return nil, errors.New("buffer length mismatch")
	}
	return append([]byte(nil), raw...), nil
}

// BaseCode extracts the return code from the native base response field 1.
func BaseCode(fields []Field) (int32, error) {
	baseRaw, err := Data(fields, 1)
	if err != nil {
		return 0, err
	}
	base, err := Decode(baseRaw)
	if err != nil {
		return 0, err
	}
	code, err := Scalar(base, 1)
	if err != nil {
		return 0, err
	}
	return int32(uint32(code)), nil
}

// RewriteFields scans a raw protobuf message byte-for-byte, invoking replace
// for each field number. When replace returns a non-nil slice, that slice
// replaces the field (an empty non-nil slice omits it); nil preserves the
// original wire bytes verbatim.
func RewriteFields(raw []byte, replace func(number uint32) []byte) ([]byte, error) {
	if len(raw) > MaxMessageBytes {
		return nil, errors.New("message too large")
	}
	out := make([]byte, 0, len(raw))
	offset := 0
	for offset < len(raw) {
		start := offset
		tagVal, err := ReadVarint(raw, &offset)
		if err != nil {
			return nil, err
		}
		number := tagVal >> 3
		wireType := tagVal & 7
		if number == 0 || number >= 1<<29 {
			return nil, errors.New("invalid protobuf field number")
		}
		switch wireType {
		case 0:
			if _, err := ReadVarint(raw, &offset); err != nil {
				return nil, err
			}
		case 1:
			if offset+8 > len(raw) {
				return nil, errors.New("truncated fixed64")
			}
			offset += 8
		case 2:
			n, err := ReadVarint(raw, &offset)
			if err != nil || n > uint64(len(raw)-offset) {
				return nil, errors.New("truncated length-delimited field")
			}
			offset += int(n)
		case 5:
			if offset+4 > len(raw) {
				return nil, errors.New("truncated fixed32")
			}
			offset += 4
		default:
			return nil, fmt.Errorf("unsupported protobuf wire type %d", wireType)
		}
		if rep := replace(uint32(number)); rep != nil {
			if len(out)+len(rep) > MaxMessageBytes {
				return nil, errors.New("message too large")
			}
			out = append(out, rep...)
		} else {
			if len(out)+(offset-start) > MaxMessageBytes {
				return nil, errors.New("message too large")
			}
			out = append(out, raw[start:offset]...)
		}
	}
	return out, nil
}
