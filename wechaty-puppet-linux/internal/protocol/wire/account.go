package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// TextSendResult is one verified newsendmsg receipt.
type TextSendResult struct {
	Accepted                   bool
	OuterCode                  int32
	ItemCode                   *int32
	ServerMessageID            *string
	ReturnedDestinationMatches bool
	ReturnedClientIDMatches    bool
}

// TextSendRequest builds CGI 522 newsendmsg.
func TextSendRequest(destination, content string, createdAt, clientID uint32, source string) ([]byte, error) {
	if createdAt == 0 || clientID == 0 {
		return nil, errors.New("invalid send timestamp/client ID")
	}
	dest, err := text(destination, 256, false)
	if err != nil {
		return nil, err
	}
	body, err := text(content, 64*1024, false)
	if err != nil {
		return nil, err
	}
	fields := [][]byte{
		protobuf.Bytes(1, protobuf.Bytes(1, dest)),
		protobuf.Bytes(2, body),
		protobuf.Uint(3, 1),
		protobuf.Uint(4, uint64(createdAt)),
		protobuf.Uint(5, uint64(clientID)),
	}
	if source != "" {
		src, err := text(source, 256*1024, false)
		if err != nil {
			return nil, err
		}
		fields = append(fields, protobuf.Bytes(6, src))
	}
	item, err := protobuf.Message(fields...)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(protobuf.Uint(1, 1), protobuf.Bytes(2, item))
}

// ClientMessageID derives the native client message ID from a task ID. It is
// not a server idempotency guarantee.
func ClientMessageID(data []byte) uint32 {
	const maxInt32 = 1<<31 - 1
	if len(data) == 0 || len(data) > maxInt32 {
		return 0
	}
	word := func(i int) uint32 {
		return uint32(binary.LittleEndian.Uint16(data[i : i+2]))
	}
	signed := func(i int) uint32 {
		return uint32(int32(int8(data[i])))
	}
	h := uint32(len(data))
	p := 0
	for i := 0; i < len(data)/4; i++ {
		h += word(p)
		tmp := (word(p+2) << 11) ^ h
		h = (h << 16) ^ tmp
		p += 4
		h += h >> 11
	}
	switch len(data) & 3 {
	case 3:
		h += word(p)
		h = (h << 16) ^ h ^ (signed(p+2) << 18)
		h += h >> 11
	case 2:
		h += word(p)
		h ^= h << 11
		h += h >> 17
	case 1:
		h += signed(p)
		h ^= h << 10
		h += h >> 1
	}
	h ^= h << 3
	h += h >> 5
	h ^= h << 4
	h += h >> 17
	h ^= h << 25
	return h + (h >> 6)
}

// DecodeTextSend parses a CGI 522 response.
func DecodeTextSend(input []byte, destination string, clientID uint32) (TextSendResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return TextSendResult{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return TextSendResult{}, err
	}
	if code != 0 {
		return TextSendResult{Accepted: false, OuterCode: code}, nil
	}
	declared, err := protobuf.Scalar(fields, 2)
	if err != nil {
		return TextSendResult{}, err
	}
	var items [][]byte
	for _, field := range fields {
		if field.Number == 3 && field.Value.Type == protobuf.BytesValue {
			items = append(items, field.Value.Bytes)
		}
	}
	if declared != 1 || len(items) != 1 {
		return TextSendResult{}, errors.New("send response cardinality differs")
	}
	item, err := protobuf.Decode(items[0])
	if err != nil {
		return TextSendResult{}, err
	}
	itemCodeValue, err := protobuf.Scalar(item, 1)
	if err != nil {
		return TextSendResult{}, err
	}
	itemCode := int32(uint32(itemCodeValue))
	returnedRaw, err := protobuf.Data(item, 2)
	if err != nil {
		return TextSendResult{}, err
	}
	returned, err := protobuf.Decode(returnedRaw)
	if err != nil {
		return TextSendResult{}, err
	}
	returnedDestination, err := protobuf.Data(returned, 1)
	if err != nil {
		return TextSendResult{}, err
	}
	for number := uint32(3); number <= 7; number++ {
		if _, err := protobuf.Scalar(item, number); err != nil {
			return TextSendResult{}, err
		}
	}
	var serverID *string
	if itemCode == 0 {
		id, err := protobuf.Scalar(item, 8)
		if err != nil || id == 0 {
			return TextSendResult{}, errors.New("accepted send has no server ID")
		}
		value := stringifyUint(id)
		serverID = &value
	}
	returnedClientID, err := protobuf.Scalar(item, 4)
	if err != nil {
		return TextSendResult{}, err
	}
	return TextSendResult{
		Accepted:                   itemCode == 0,
		OuterCode:                  code,
		ItemCode:                   &itemCode,
		ServerMessageID:            serverID,
		ReturnedDestinationMatches: bytes.Equal(returnedDestination, []byte(destination)),
		ReturnedClientIDMatches:    returnedClientID == uint64(clientID),
	}, nil
}

// LogoutResult is one decoded CGI 282 logout reply. Acceptance does not
// establish saved-device revocation or removal from the phone's device list.
type LogoutResult struct {
	ServiceCode int32
	Accepted    bool
}

// LogoutRequest builds CGI 282 logout.
func LogoutRequest(profile *DeviceProfile, uin uint32) ([]byte, error) {
	if uin == 0 {
		return nil, errors.New("invalid logout account")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(protobuf.Bytes(1, base))
}

// DecodeLogout parses a CGI 282 response and preserves a non-zero service code.
func DecodeLogout(input []byte) (LogoutResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return LogoutResult{}, err
	}
	baseRaw, err := protobuf.Data(fields, 1)
	if err != nil {
		return LogoutResult{}, err
	}
	base, err := protobuf.Decode(baseRaw)
	if err != nil {
		return LogoutResult{}, err
	}
	raw, err := protobuf.Scalar(base, 1)
	if err != nil {
		return LogoutResult{}, err
	}
	code := int32(uint32(raw))
	if raw > math.MaxUint32 && raw != uint64(int64(code)) {
		return LogoutResult{}, errors.New("invalid logout response status")
	}
	return LogoutResult{ServiceCode: code, Accepted: code == 0}, nil
}

// SyncCommand is one numbered NewSync command.
type SyncCommand struct {
	ID      int32
	Payload []byte
}

// SyncBatch is one decoded NewSync page.
type SyncBatch struct {
	Code         int32
	Flags        uint32
	Cursor       []byte
	Commands     []SyncCommand
	Continuation bool
}

// SyncRequest builds CGI 138 newsync. cursor must be non-empty; callers send
// []byte{0} for an initial sync.
func SyncRequest(cursor []byte, deviceType string, scene uint32) ([]byte, error) {
	if len(cursor) == 0 || len(cursor) > 65536 {
		return nil, errors.New("invalid sync cursor")
	}
	device, err := text(deviceType, 1024, false)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, protobuf.Uint(1, 0)),
		protobuf.Uint(2, 7),
		protobuf.Bytes(3, protobuf.Buffer(cursor)),
		protobuf.Uint(4, uint64(scene)),
		protobuf.Bytes(5, device),
		protobuf.Uint(9, 0),
	)
}

// DecodeSync parses a CGI 138 response and merges its cursor with prior.
func DecodeSync(input, prior []byte) (SyncBatch, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return SyncBatch{}, err
	}
	codeValue, err := protobuf.Scalar(fields, 1)
	if err != nil {
		return SyncBatch{}, err
	}
	code := int32(uint32(codeValue))
	if code != -2006 {
		if code != 0 {
			return SyncBatch{}, &ServiceRejected{Service: "sync", Code: code}
		}
	}
	listRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		return SyncBatch{}, err
	}
	list, err := protobuf.Decode(listRaw)
	if err != nil {
		return SyncBatch{}, err
	}
	flagsValue, err := protobuf.Scalar(fields, 3)
	if err != nil {
		return SyncBatch{}, err
	}
	flags, err := toUint32(flagsValue)
	if err != nil {
		return SyncBatch{}, err
	}
	incomingRaw, err := protobuf.Data(fields, 4)
	if err != nil {
		return SyncBatch{}, err
	}
	incoming, err := protobuf.Unbuffer(incomingRaw)
	if err != nil {
		return SyncBatch{}, err
	}
	if len(incoming) != 0 {
		if _, err := decodeCursor(incoming); err != nil {
			return SyncBatch{}, err
		}
	}
	var commands []SyncCommand
	for _, field := range list {
		if field.Number != 2 || field.Value.Type != protobuf.BytesValue {
			continue
		}
		item, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return SyncBatch{}, err
		}
		idValue, err := protobuf.Scalar(item, 1)
		if err != nil {
			return SyncBatch{}, err
		}
		payloadRaw, err := protobuf.Data(item, 2)
		if err != nil {
			return SyncBatch{}, err
		}
		payload, err := protobuf.Unbuffer(payloadRaw)
		if err != nil {
			return SyncBatch{}, err
		}
		commands = append(commands, SyncCommand{ID: int32(uint32(idValue)), Payload: payload})
	}
	count, err := protobuf.Scalar(list, 1)
	if err != nil || count != uint64(len(commands)) {
		return SyncBatch{}, errors.New("sync command count mismatch")
	}
	cursor, err := ApplyCursor(prior, incoming, code)
	if err != nil {
		return SyncBatch{}, err
	}
	sent := prior
	if len(sent) == 0 {
		sent = []byte{0}
	}
	return SyncBatch{
		Code:         code,
		Flags:        flags,
		Cursor:       cursor,
		Commands:     commands,
		Continuation: flags&7 != 0 && !bytes.Equal(incoming, sent),
	}, nil
}

type cursorPair struct {
	key   uint32
	value uint32
}

func decodeCursor(input []byte) ([]cursorPair, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return nil, err
	}
	first, err := protobuf.Scalar(fields, 1)
	if err != nil {
		return nil, err
	}
	if _, err := toUint32(first); err != nil {
		return nil, err
	}
	var out []cursorPair
	for _, field := range fields {
		if field.Number != 2 || field.Value.Type != protobuf.BytesValue {
			continue
		}
		nested, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return nil, err
		}
		keyValue, err := protobuf.Scalar(nested, 1)
		if err != nil {
			return nil, err
		}
		valueValue, err := protobuf.Scalar(nested, 2)
		if err != nil {
			return nil, err
		}
		key, err := toUint32(keyValue)
		if err != nil {
			return nil, err
		}
		value, err := toUint32(valueValue)
		if err != nil {
			return nil, err
		}
		out = append(out, cursorPair{key: key, value: value})
	}
	return out, nil
}

// ApplyCursor merges a returned SyncKey with the prior cursor.
func ApplyCursor(prior, incoming []byte, code int32) ([]byte, error) {
	if code == -2006 {
		return append([]byte(nil), incoming...), nil
	}
	if code != 0 {
		return nil, errors.New("unsupported sync status")
	}
	if len(incoming) == 0 {
		return append([]byte(nil), prior...), nil
	}
	if len(prior) == 0 {
		return append([]byte(nil), incoming...), nil
	}
	priorPairs, err := decodeCursor(prior)
	if err != nil {
		return nil, err
	}
	incomingPairs, err := decodeCursor(incoming)
	if err != nil {
		return nil, err
	}
	merged := make(map[uint32]uint32, len(priorPairs)+len(incomingPairs))
	for _, pair := range priorPairs {
		merged[pair.key] = pair.value
	}
	for _, pair := range incomingPairs {
		if pair.value > merged[pair.key] {
			merged[pair.key] = pair.value
		}
	}
	keys := make([]uint32, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	parts := [][]byte{protobuf.Uint(1, uint64(len(keys)))}
	for _, key := range keys {
		entry, err := protobuf.Message(
			protobuf.Uint(1, uint64(key)),
			protobuf.Uint(2, uint64(merged[key])),
		)
		if err != nil {
			return nil, err
		}
		parts = append(parts, protobuf.Bytes(2, entry))
	}
	return protobuf.Message(parts...)
}

// AddMessage is one decoded AddMsg command (command ID 5).
type AddMessage struct {
	From            string
	To              string
	Peer            string
	SenderID        *string
	Outgoing        bool
	ServerMessageID *string
	Numbered1       int32
	MessageType     int32
	Content         []byte
	ContentText     *string
	Numbered6       uint32
	Numbered7       uint32
	InlineData      []byte
	CreatedAt       uint32
	MsgSource       []byte
	Opaque11        []byte
	Numbered13      *uint32
	Raw             []byte
}

// DecodeAddMessage parses command ID 5 for the given account.
func DecodeAddMessage(input []byte, ownUsername string) (AddMessage, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return AddMessage{}, err
	}
	sk := func(n uint32) ([]byte, error) {
		raw, err := protobuf.Data(fields, n)
		if err != nil {
			return nil, err
		}
		nested, err := protobuf.Decode(raw)
		if err != nil {
			return nil, err
		}
		value, _, err := protobuf.OptionalData(nested, 1)
		if err != nil {
			return nil, err
		}
		return append([]byte(nil), value...), nil
	}
	fromRaw, err := sk(2)
	if err != nil {
		return AddMessage{}, err
	}
	toRaw, err := sk(3)
	if err != nil {
		return AddMessage{}, err
	}
	if !utf8.Valid(fromRaw) || !utf8.Valid(toRaw) {
		return AddMessage{}, errors.New("invalid message identities")
	}
	from, to := string(fromRaw), string(toRaw)
	if from == "" || to == "" || len(from) > 512 || len(to) > 512 || ownUsername == "" {
		return AddMessage{}, errors.New("invalid message identities")
	}
	typeValue, err := protobuf.Scalar(fields, 4)
	if err != nil {
		return AddMessage{}, err
	}
	messageType := int32(uint32(typeValue))
	peer := from
	if messageType == 10000 {
		peer = from
	} else if from == ownUsername {
		peer = to
	}
	if from != ownUsername && to != ownUsername && !isGroupChatID(peer) {
		return AddMessage{}, errors.New("message does not match account")
	}
	content, err := sk(5)
	if err != nil {
		return AddMessage{}, err
	}
	var contentText *string
	if utf8.Valid(content) {
		value := string(content)
		contentText = &value
	}
	serverID, err := optionalUintString(fields, 12)
	if err != nil {
		return AddMessage{}, err
	}
	numbered13, err := optionalUint32(fields, 13)
	if err != nil {
		return AddMessage{}, err
	}
	numbered1Value, err := protobuf.Scalar(fields, 1)
	if err != nil {
		return AddMessage{}, err
	}
	number6Value, err := protobuf.Scalar(fields, 6)
	if err != nil {
		return AddMessage{}, err
	}
	number6, err := toUint32(number6Value)
	if err != nil {
		return AddMessage{}, err
	}
	number7Value, err := protobuf.Scalar(fields, 7)
	if err != nil {
		return AddMessage{}, err
	}
	number7, err := toUint32(number7Value)
	if err != nil {
		return AddMessage{}, err
	}
	inlineRaw, err := protobuf.Data(fields, 8)
	if err != nil {
		return AddMessage{}, err
	}
	inline, err := protobuf.Unbuffer(inlineRaw)
	if err != nil {
		return AddMessage{}, err
	}
	createdValue, err := protobuf.Scalar(fields, 9)
	if err != nil {
		return AddMessage{}, err
	}
	created, err := toUint32(createdValue)
	if err != nil {
		return AddMessage{}, err
	}
	msgSource, _, err := protobuf.OptionalData(fields, 10)
	if err != nil {
		return AddMessage{}, err
	}
	opaque11, _, err := protobuf.OptionalData(fields, 11)
	if err != nil {
		return AddMessage{}, err
	}
	var senderID *string
	if !isGroupChatID(from) {
		value := from
		senderID = &value
	}
	return AddMessage{
		From:            from,
		To:              to,
		Peer:            peer,
		SenderID:        senderID,
		Outgoing:        from == ownUsername,
		ServerMessageID: serverID,
		Numbered1:       int32(uint32(numbered1Value)),
		MessageType:     messageType,
		Content:         content,
		ContentText:     contentText,
		Numbered6:       number6,
		Numbered7:       number7,
		InlineData:      inline,
		CreatedAt:       created,
		MsgSource:       append([]byte(nil), msgSource...),
		Opaque11:        append([]byte(nil), opaque11...),
		Numbered13:      numbered13,
		Raw:             append([]byte(nil), input...),
	}, nil
}

func isGroupChatID(value string) bool {
	return strings.HasSuffix(value, "@chatroom") || strings.HasSuffix(value, "@im.chatroom")
}

func optionalUintString(fields []protobuf.Field, number uint32) (*string, error) {
	value, err := protobuf.Optional(fields, number)
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, nil
	}
	if value.Type != protobuf.VarintValue {
		return nil, errors.New("invalid message server ID")
	}
	if value.Varint == 0 {
		return nil, nil
	}
	out := stringifyUint(value.Varint)
	return &out, nil
}

func optionalUint32(fields []protobuf.Field, number uint32) (*uint32, error) {
	value, err := protobuf.Optional(fields, number)
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, nil
	}
	if value.Type != protobuf.VarintValue {
		return nil, errors.New("invalid numbered field")
	}
	out, err := toUint32(value.Varint)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func toUint32(value uint64) (uint32, error) {
	if value > 1<<32-1 {
		return 0, errors.New("value exceeds uint32")
	}
	return uint32(value), nil
}

func stringifyUint(value uint64) string {
	var buf [20]byte
	i := len(buf)
	if value == 0 {
		return "0"
	}
	for value > 0 {
		i--
		buf[i] = byte('0' + value%10)
		value /= 10
	}
	return string(buf[i:])
}
