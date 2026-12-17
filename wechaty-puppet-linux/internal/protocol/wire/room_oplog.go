package wire

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// RoomRenameRequest builds the CGI 681 oplog rename operation.
func RoomRenameRequest(ownUsername, roomID, name string) ([]byte, error) {
	if err := validRoomIdentity(ownUsername); err != nil {
		return nil, err
	}
	if err := validGroupIdentity(roomID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(name) == "" || len(name) > maxRoomTitleBytes || !utf8.ValidString(name) {
		return nil, errors.New("invalid group title")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return nil, errors.New("invalid group title")
		}
	}
	payload, err := protobuf.Message(
		protobuf.Bytes(1, roomSK(roomID)),
		protobuf.Bytes(2, roomSK(name)),
	)
	if err != nil {
		return nil, err
	}
	return roomOplogRequest(27, payload)
}

// RoomLeaveRequests builds the ordered CGI 681 oplog cleanup and quit steps.
func RoomLeaveRequests(ownUsername, roomID string) ([][]byte, error) {
	if err := validRoomIdentity(ownUsername); err != nil {
		return nil, err
	}
	if err := validGroupIdentity(roomID); err != nil {
		return nil, err
	}
	removeSelf, err := protobuf.Message(
		protobuf.Bytes(1, roomSK(roomID)),
		protobuf.Bytes(2, roomSK(ownUsername)),
	)
	if err != nil {
		return nil, err
	}
	cleanup := protobuf.Bytes(1, roomSK(roomID))
	first, err := roomOplogRequest(4, cleanup)
	if err != nil {
		return nil, err
	}
	second, err := roomOplogRequest(7, cleanup)
	if err != nil {
		return nil, err
	}
	third, err := roomOplogRequest(16, removeSelf)
	if err != nil {
		return nil, err
	}
	return [][]byte{first, second, third}, nil
}

func roomOplogRequest(opcode uint32, payload []byte) ([]byte, error) {
	item, err := protobuf.Message(
		protobuf.Uint(1, uint64(opcode)),
		protobuf.Bytes(2, protobuf.Buffer(payload)),
	)
	if err != nil {
		return nil, err
	}
	list, err := protobuf.Message(
		protobuf.Uint(1, 1),
		protobuf.Bytes(2, item),
	)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(protobuf.Bytes(1, list))
}

// DecodeRoomOplog parses one CGI 681 oplog reply. The outer status and the
// single signed command result are both checked; -433 remains uncertain.
func DecodeRoomOplog(input []byte) (RoomMutationResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return RoomMutationResult{}, err
	}
	rawCode, err := protobuf.Scalar(fields, 1)
	if err != nil {
		return RoomMutationResult{}, err
	}
	code, err := signed32(rawCode)
	if err != nil {
		return RoomMutationResult{}, err
	}
	result := RoomMutationResult{ServiceCode: code}
	if code != 0 {
		result.Uncertain = code == -433
		return result, nil
	}
	raw, err := protobuf.Data(fields, 2)
	if err != nil {
		return RoomMutationResult{}, err
	}
	ret, err := protobuf.Decode(raw)
	if err != nil {
		return RoomMutationResult{}, err
	}
	count, err := roomUint32(ret, 1)
	if err != nil {
		return RoomMutationResult{}, err
	}
	var values []int32
	for _, field := range ret {
		if field.Number != 2 {
			continue
		}
		switch field.Value.Type {
		case protobuf.BytesValue:
			offset := 0
			for offset < len(field.Value.Bytes) {
				value, err := protobuf.ReadVarint(field.Value.Bytes, &offset)
				if err != nil {
					return RoomMutationResult{}, err
				}
				command, err := signed32(value)
				if err != nil {
					return RoomMutationResult{}, err
				}
				values = append(values, command)
			}
		case protobuf.VarintValue:
			command, err := signed32(field.Value.Varint)
			if err != nil {
				return RoomMutationResult{}, err
			}
			values = append(values, command)
		default:
			return RoomMutationResult{}, errors.New("invalid group command reply")
		}
	}
	if count != 1 || len(values) != 1 {
		return RoomMutationResult{}, errors.New("invalid group command count")
	}
	result.Accepted = values[0] == 0
	result.ServiceCode = values[0]
	result.Uncertain = values[0] == -433
	return result, nil
}
