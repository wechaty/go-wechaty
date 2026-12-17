package mmtls

import (
	"encoding/binary"
	"errors"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
)

// Longlink is one long-link application packet.
type Longlink struct {
	Command  uint32
	Sequence uint32
	Payload  []byte
}

// PackLonglink frames one long-link packet.
func PackLonglink(command, sequence uint32, payload []byte) ([]byte, error) {
	if len(payload) > 65503 {
		return nil, errors.New("longlink body too large")
	}
	out := make([]byte, 16+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(16+len(payload)))
	binary.BigEndian.PutUint16(out[4:6], 0x10)
	binary.BigEndian.PutUint16(out[6:8], 1)
	binary.BigEndian.PutUint32(out[8:12], command)
	binary.BigEndian.PutUint32(out[12:16], sequence)
	copy(out[16:], payload)
	return out, nil
}

// UnpackLonglink parses one long-link packet.
func UnpackLonglink(input []byte) (Longlink, error) {
	if len(input) < 16 {
		return Longlink{}, errors.New("invalid longlink envelope")
	}
	c := NewCursor(input)
	length, err := c.Uint(4)
	if err != nil || length != uint64(len(input)) {
		return Longlink{}, errors.New("invalid longlink envelope")
	}
	if kind, err := c.Uint(2); err != nil || kind != 0x10 {
		return Longlink{}, errors.New("invalid longlink envelope")
	}
	if version, err := c.Uint(2); err != nil || version != 1 {
		return Longlink{}, errors.New("invalid longlink envelope")
	}
	command, err := c.Uint(4)
	if err != nil {
		return Longlink{}, err
	}
	sequence, err := c.Uint(4)
	if err != nil {
		return Longlink{}, err
	}
	payload, err := c.Take(len(input) - 16)
	if err != nil {
		return Longlink{}, err
	}
	return Longlink{Command: uint32(command), Sequence: uint32(sequence), Payload: append([]byte(nil), payload...)}, nil
}

// LonglinkDecoder reassembles long-link packets across transport records.
type LonglinkDecoder struct {
	pending    []byte
	maxPayload int
}

// NewLonglinkDecoder returns a decoder with the protocol payload bound.
func NewLonglinkDecoder() *LonglinkDecoder {
	return &LonglinkDecoder{maxPayload: limits.MaxMessageBytes}
}

// Feed appends transport bytes.
func (d *LonglinkDecoder) Feed(bytes []byte) error {
	if d.maxPayload <= 0 {
		d.maxPayload = limits.MaxMessageBytes
	}
	if len(d.pending)+len(bytes) > d.maxPayload+65540 {
		return errors.New("longlink pending packet limit")
	}
	d.pending = append(d.pending, bytes...)
	return nil
}

// NextPacket returns the next complete packet, if any.
func (d *LonglinkDecoder) NextPacket() (Longlink, bool, error) {
	if len(d.pending) < 4 {
		return Longlink{}, false, nil
	}
	n := binary.BigEndian.Uint32(d.pending[:4])
	if n < 16 || uint64(n) > uint64(d.maxPayload)+16 {
		return Longlink{}, false, errors.New("invalid longlink packet length")
	}
	if len(d.pending) >= 8 && (d.pending[4] != 0 || d.pending[5] != 16 || d.pending[6] != 0 || d.pending[7] != 1) {
		return Longlink{}, false, errors.New("invalid longlink envelope")
	}
	if uint64(len(d.pending)) < uint64(n) {
		return Longlink{}, false, nil
	}
	packet, err := UnpackLonglink(d.pending[:n])
	if err != nil {
		return Longlink{}, false, err
	}
	d.pending = d.pending[n:]
	return packet, true, nil
}
