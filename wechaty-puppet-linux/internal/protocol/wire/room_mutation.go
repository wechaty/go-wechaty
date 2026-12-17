package wire

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

const (
	maxRoomMembers       = 40
	maxRoomIdentityBytes = 256
	maxRoomTitleBytes    = 512
)

// RoomMutationKind selects one ordinary group mutation.
type RoomMutationKind uint8

const (
	// RoomCreate creates a group with the supplied non-self members.
	RoomCreate RoomMutationKind = iota + 1
	// RoomAddMembers adds non-self members to an existing group.
	RoomAddMembers
	// RoomRemoveMembers removes non-self members from an existing group.
	RoomRemoveMembers
)

// RoomMutationResult is one verified group-mutation reply.
type RoomMutationResult struct {
	Accepted    bool
	ServiceCode int32
	RoomID      string
	Uncertain   bool
}

// RoomMutationRequest builds one CGI 119/120/179 group mutation.
func RoomMutationRequest(profile *DeviceProfile, uin uint32, ownUsername string,
	kind RoomMutationKind, roomID, name string, members []string) ([]byte, error) {
	if err := validRoomIdentity(ownUsername); err != nil {
		return nil, err
	}
	switch kind {
	case RoomCreate:
		if err := validRoomMembers(members, ownUsername, 2); err != nil {
			return nil, err
		}
		if err := validRoomTitle(name); err != nil {
			return nil, err
		}
	case RoomAddMembers, RoomRemoveMembers:
		if err := validGroupIdentity(roomID); err != nil {
			return nil, err
		}
		if err := validRoomMembers(members, ownUsername, 1); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("invalid room mutation")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	switch kind {
	case RoomCreate:
		fields := [][]byte{
			protobuf.Bytes(1, base),
			protobuf.Bytes(2, roomSK(name)),
			protobuf.Uint(3, uint64(len(members))),
		}
		for _, member := range members {
			fields = append(fields, roomMemberField(4, member))
		}
		return protobuf.Message(fields...)
	case RoomAddMembers, RoomRemoveMembers:
		fields := [][]byte{
			protobuf.Bytes(1, base),
			protobuf.Uint(2, uint64(len(members))),
		}
		for _, member := range members {
			fields = append(fields, roomMemberField(3, member))
		}
		if kind == RoomAddMembers {
			fields = append(fields, protobuf.Bytes(4, roomSK(roomID)))
		} else {
			fields = append(fields, protobuf.Bytes(4, []byte(roomID)), protobuf.Uint(5, 0))
		}
		return protobuf.Message(fields...)
	default:
		return nil, errors.New("invalid room mutation")
	}
}

// DecodeRoomMutation parses one CGI 119/120/179 reply. A non-zero service code
// is a rejection; -433 remains explicitly uncertain.
func DecodeRoomMutation(input []byte, kind RoomMutationKind, requested []string) (RoomMutationResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return RoomMutationResult{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return RoomMutationResult{}, err
	}
	result := RoomMutationResult{ServiceCode: code}
	if code != 0 {
		result.Uncertain = code == -433
		return result, nil
	}
	switch kind {
	case RoomCreate:
		roomID, err := roomTextField(fields, 7)
		if err != nil {
			return RoomMutationResult{}, err
		}
		if err := validGroupIdentity(roomID); err != nil {
			return RoomMutationResult{}, errors.New("missing created group")
		}
		if _, err := roomTextField(fields, 2); err != nil {
			return RoomMutationResult{}, err
		}
		if _, err := roomTextField(fields, 3); err != nil {
			return RoomMutationResult{}, err
		}
		if _, err := roomTextField(fields, 4); err != nil {
			return RoomMutationResult{}, err
		}
		if _, err := roomUint32(fields, 5); err != nil {
			return RoomMutationResult{}, err
		}
		raw, err := protobuf.Data(fields, 8)
		if err != nil {
			return RoomMutationResult{}, err
		}
		if _, err := protobuf.Unbuffer(raw); err != nil {
			return RoomMutationResult{}, err
		}
		if err := decodeRoomMemberReplies(fields, 6, requested, false); err != nil {
			return RoomMutationResult{}, err
		}
		result.RoomID = roomID
	case RoomAddMembers, RoomRemoveMembers:
		if _, err := roomUint32(fields, 2); err != nil {
			return RoomMutationResult{}, err
		}
		if err := decodeRoomMemberReplies(fields, 3, requested, kind == RoomRemoveMembers); err != nil {
			return RoomMutationResult{}, err
		}
	default:
		return RoomMutationResult{}, errors.New("invalid room mutation")
	}
	result.Accepted = true
	return result, nil
}

func validRoomIdentity(value string) error {
	if value == "" || len(value) > maxRoomIdentityBytes || !utf8.ValidString(value) {
		return errors.New("invalid group identity")
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("invalid group identity")
		}
	}
	return nil
}

func validGroupIdentity(value string) error {
	if err := validRoomIdentity(value); err != nil {
		return err
	}
	if !strings.HasSuffix(value, "@chatroom") || len(value) <= len("@chatroom") {
		return errors.New("invalid group identity")
	}
	return nil
}

func validRoomMembers(members []string, own string, minimum int) error {
	if len(members) < minimum || len(members) > maxRoomMembers {
		return errors.New("invalid group members")
	}
	seen := make(map[string]bool, len(members))
	for _, member := range members {
		if err := validRoomIdentity(member); err != nil || member == own ||
			strings.Contains(member, "@") || seen[member] {
			return errors.New("invalid group members")
		}
		seen[member] = true
	}
	return nil
}

func validRoomTitle(value string) error {
	if len(value) > maxRoomTitleBytes || !utf8.ValidString(value) {
		return errors.New("invalid group title")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.New("invalid group title")
		}
	}
	return nil
}

func roomSK(value string) []byte {
	return protobuf.Bytes(1, []byte(value))
}

func roomMemberField(number uint32, member string) []byte {
	return protobuf.Bytes(number, protobuf.Bytes(1, roomSK(member)))
}

func roomTextField(fields []protobuf.Field, number uint32) (string, error) {
	raw, err := protobuf.Data(fields, number)
	if err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", nil
	}
	nested, err := protobuf.Decode(raw)
	if err != nil {
		return "", err
	}
	value, err := protobuf.Data(nested, 1)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(value) {
		return "", errors.New("invalid group text")
	}
	return string(value), nil
}

func roomUint32(fields []protobuf.Field, number uint32) (uint32, error) {
	value, err := protobuf.Scalar(fields, number)
	if err != nil || value > 1<<32-1 {
		return 0, errors.New("invalid group number")
	}
	return uint32(value), nil
}

func decodeRoomMemberReplies(fields []protobuf.Field, number uint32, requested []string, remove bool) error {
	allowed := make(map[string]bool, len(requested))
	for _, username := range requested {
		allowed[username] = true
	}
	seen := make(map[string]bool)
	for _, field := range fields {
		if field.Number != number {
			continue
		}
		if field.Value.Type != protobuf.BytesValue {
			return errors.New("invalid group member reply")
		}
		member, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return err
		}
		username, err := roomTextField(member, 1)
		if err != nil {
			return err
		}
		if !allowed[username] || seen[username] {
			return fmt.Errorf("foreign group member reply %q", username)
		}
		seen[username] = true
		if remove {
			continue
		}
		if _, err := roomUint32(member, 2); err != nil {
			return err
		}
		if _, err := roomTextField(member, 3); err != nil {
			return err
		}
		for _, name := range []uint32{4, 5, 9, 10, 11} {
			if _, err := roomTextField(member, name); err != nil {
				return err
			}
		}
		value, err := protobuf.Scalar(member, 6)
		if err != nil {
			return err
		}
		if _, err := signed32(value); err != nil {
			return err
		}
		if _, err := roomUint32(member, 12); err != nil {
			return err
		}
	}
	return nil
}
