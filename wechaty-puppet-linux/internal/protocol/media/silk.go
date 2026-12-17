package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strconv"
	"strings"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const (
	silkFrameMS        = 20
	silkMaxDecodeMS    = 300_000
	silkMaxDecodeBytes = 1 << 20
	silkMaxPacketBytes = 5120
)

var silkMagic = []byte("#!SILK_V3")

func silkHeaderOffset(input []byte) (int, bool) {
	if len(input) >= 10 && bytes.Equal(input[1:10], silkMagic) {
		return 10, true
	}
	if len(input) >= 9 && bytes.Equal(input[:9], silkMagic) {
		return 9, true
	}
	return 0, false
}

// IsSILK reports whether input starts with a headerless or 1-byte-prefixed #!SILK_V3 signature.
func IsSILK(input []byte) bool {
	_, ok := silkHeaderOffset(input)
	return ok
}

// ValidateSILKFraming validates a SILK v3 stream's header, packet lengths, and
// duration bounds matching upstream silk.rs, returning total duration in ms.
func ValidateSILKFraming(input []byte) (uint32, error) {
	p, ok := silkHeaderOffset(input)
	if !ok || len(input) < p+2 || len(input) > silkMaxDecodeBytes {
		return 0, errors.New("invalid_silk_stream")
	}
	var packets uint32
	for p < len(input) {
		if p+2 > len(input) {
			return 0, errors.New("invalid_silk_packet")
		}
		n := int(int16(binary.LittleEndian.Uint16(input[p : p+2])))
		p += 2
		if n < 0 {
			break
		}
		if n > silkMaxPacketBytes || n > len(input)-p {
			return 0, errors.New("invalid_silk_packet")
		}
		p += n
		packets++
		if packets > silkMaxDecodeMS/silkFrameMS {
			return 0, errors.New("voice_duration_limit")
		}
	}
	if packets == 0 {
		return 0, errors.New("empty_silk_stream")
	}
	return packets * silkFrameMS, nil
}

// NormalizeSILKForUpload validates SILK framing and ensures the leading 0x02
// WeChat prefix plus upload duration (<=60s) and byte (<=256 KiB) bounds.
func NormalizeSILKForUpload(input []byte) ([]byte, uint32, error) {
	durationMS, err := ValidateSILKFraming(input)
	if err != nil {
		return nil, 0, err
	}
	if durationMS == 0 || durationMS > wire.MaxVoiceNoteMS {
		return nil, 0, errors.New("voice_duration_limit")
	}
	var out []byte
	if bytes.HasPrefix(input, silkMagic) {
		out = make([]byte, 1+len(input))
		out[0] = 0x02
		copy(out[1:], input)
	} else {
		out = append([]byte(nil), input...)
		out[0] = 0x02
	}
	if len(out) < 12 || len(out) > wire.MaxVoiceNoteBytes {
		return nil, 0, errors.New("voice_size_limit")
	}
	return out, durationMS, nil
}

// VoiceXML renders local metadata XML for an accepted voice upload, matching
// upstream media_send.rs:local_voice_xml.
func VoiceXML(encodedBytes int, durationMS uint32) (string, error) {
	if encodedBytes <= 0 || encodedBytes > wire.MaxVoiceNoteBytes ||
		durationMS == 0 || durationMS > wire.MaxVoiceNoteMS {
		return "", errors.New("invalid voice note metadata")
	}
	var b strings.Builder
	b.WriteString(`<msg><voicemsg voiceformat="4" length="`)
	b.WriteString(strconv.Itoa(encodedBytes))
	b.WriteString(`" voicelength="`)
	b.WriteString(strconv.FormatUint(uint64(durationMS), 10))
	b.WriteString(`" endflag="1" /></msg>`)
	return b.String(), nil
}
