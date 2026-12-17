package wire

import (
	"encoding/binary"
	"errors"
	"math"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

const (
	// PushCommandSelector is the long-link notification command carrying a
	// four-byte big-endian selector.
	PushCommandSelector uint32 = 24
	// PushCommandContactHint announces a contact metadata change (biz 11).
	PushCommandContactHint uint32 = 356
	// ContactReliableBiz is bit 11 of the action-11 ReliableNotify biz mask.
	ContactReliableBiz uint64 = 1 << 11
	// ContactSyncSelector is the historical contact-sync bit used in tests.
	ContactSyncSelector uint32 = 0x20004
)

// PushNotification is one decoded long-link notification.
type PushNotification struct {
	Command  uint32
	Selector uint32
}

// DecodePushNotification parses a notification packet. Unknown or irrelevant
// commands return ok=false and no error.
func DecodePushNotification(command, sequence uint32, payload []byte) (PushNotification, bool, error) {
	if sequence != 0 {
		return PushNotification{}, false, nil
	}
	switch command {
	case PushCommandSelector:
		if len(payload) != 4 {
			return PushNotification{}, false, errors.New("invalid push selector")
		}
		selector := binary.BigEndian.Uint32(payload)
		if selector&7 == 0 {
			return PushNotification{}, false, nil
		}
		return PushNotification{Command: command, Selector: selector}, true, nil
	case PushCommandContactHint:
		if len(payload) > 128*1024 {
			return PushNotification{}, false, errors.New("contact hint exceeds limit")
		}
		fields, err := protobuf.Decode(payload)
		if err != nil {
			return PushNotification{}, false, err
		}
		kind, err := protobuf.Scalar(fields, 2)
		if err != nil {
			return PushNotification{}, false, err
		}
		if kind != 11 {
			return PushNotification{}, false, nil
		}
		noticeRaw, present, err := protobuf.OptionalData(fields, 3)
		if err != nil {
			return PushNotification{}, false, err
		}
		if !present {
			return PushNotification{}, false, nil
		}
		notice, err := protobuf.Decode(noticeRaw)
		if err != nil {
			return PushNotification{}, false, err
		}
		maskField, err := protobuf.Optional(notice, 1)
		if err != nil {
			return PushNotification{}, false, err
		}
		if maskField == nil || maskField.Type != protobuf.VarintValue {
			return PushNotification{}, false, nil
		}
		if maskField.Varint&ContactReliableBiz == 0 {
			return PushNotification{}, false, nil
		}
		var selector uint32
		selectorRaw, present, err := protobuf.OptionalData(notice, 2)
		if err != nil {
			return PushNotification{}, false, err
		}
		if present && len(selectorRaw) != 0 {
			selectors, err := protobuf.Decode(selectorRaw)
			if err != nil {
				return PushNotification{}, false, err
			}
			value, err := protobuf.Optional(selectors, 1)
			if err != nil {
				return PushNotification{}, false, err
			}
			if value != nil && value.Type == protobuf.VarintValue && value.Varint <= math.MaxUint32 {
				selector = uint32(value.Varint)
			}
		}
		return PushNotification{Command: command, Selector: selector}, true, nil
	default:
		return PushNotification{}, false, nil
	}
}

// Heartbeat is one decoded CGI 518 heartbeat reply.
type Heartbeat struct {
	NextInterval uint32
	Selector     uint32
}

// HeartbeatRequest builds the CGI 518 heartbeat request carried on the long link.
func HeartbeatRequest(profile *DeviceProfile, uin uint32, cursor []byte) ([]byte, error) {
	if len(cursor) > 65536 {
		return nil, errors.New("invalid heartbeat cursor")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Uint(2, uint64(UnixTime())),
		protobuf.Bytes(3, protobuf.Buffer(cursor)),
	)
}

// DecodeHeartbeat parses a CGI 518 response and preserves service rejections.
func DecodeHeartbeat(input []byte) (Heartbeat, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return Heartbeat{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return Heartbeat{}, err
	}
	if err := checkCode("heartbeat", code); err != nil {
		return Heartbeat{}, err
	}
	interval, err := protobuf.Scalar(fields, 2)
	if err != nil || interval > math.MaxUint32 {
		return Heartbeat{}, errors.New("invalid heartbeat interval")
	}
	selector, err := protobuf.Scalar(fields, 3)
	if err != nil || selector > math.MaxUint32 {
		return Heartbeat{}, errors.New("invalid heartbeat selector")
	}
	return Heartbeat{NextInterval: uint32(interval), Selector: uint32(selector)}, nil
}
