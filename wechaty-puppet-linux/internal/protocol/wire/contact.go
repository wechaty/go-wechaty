package wire

import (
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

const (
	maxContactIdentityBytes = 256
	maxContactRemarkBytes   = 256
)

// ErrContactUnavailable reports a lookup slot the service marked unavailable.
var ErrContactUnavailable = errors.New("contact unavailable")

// ContactRecord is one raw ModContact plus its readable identity and metadata
// fields. Raw is retained so remark writes can preserve unknown fields.
type ContactRecord struct {
	Username       string
	Nickname       string
	Remark         string
	Alias          string
	LargeAvatarURL string
	SmallAvatarURL string
	Sex            uint32
	BitMask        uint32
	BitVal         uint32
	Province       string
	City           string
	Signature      string
	ChatRoomOwner  string
	Raw            []byte
}

// ContactLookup is one decoded CGI 182 batch contact lookup reply.
type ContactLookup struct {
	Contacts []ContactRecord
	Results  []int32
}

// InitContactPage is one decoded CGI 851 initcontact pagination reply.
type InitContactPage struct {
	ContactSequence uint32
	RoomSequence    uint32
	More            bool
	Usernames       []string
}

// ContactLookupRequest builds one CGI 182 getcontact request for a single user.
func ContactLookupRequest(profile *DeviceProfile, uin uint32, username string) ([]byte, error) {
	return ContactsLookupRequest(profile, uin, []string{username})
}

// ContactsLookupRequest builds one CGI 182 getcontact request for 1 or 2
// distinct identities, matching upstream Linux 4.1.13.26 batch bounds.
func ContactsLookupRequest(profile *DeviceProfile, uin uint32, usernames []string) ([]byte, error) {
	if len(usernames) == 0 || len(usernames) > 2 {
		return nil, errors.New("supported contact batch is 1 or 2 identities")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(usernames))
	parts := [][]byte{
		protobuf.Bytes(1, base),
		protobuf.Uint(2, uint64(len(usernames))),
	}
	for _, username := range usernames {
		user, err := text(username, maxContactIdentityBytes, false)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[username]; dup {
			return nil, errors.New("duplicate requested contact")
		}
		seen[username] = struct{}{}
		parts = append(parts, protobuf.Bytes(3, protobuf.Bytes(1, user)))
	}
	parts = append(parts, protobuf.Uint(4, 0), protobuf.Uint(6, 0))
	return protobuf.Message(parts...)
}

// DecodeContactLookup parses one CGI 182 reply for a single requested contact.
func DecodeContactLookup(input []byte, requested string) (ContactRecord, error) {
	lookup, err := DecodeContactsLookup(input, []string{requested})
	if err != nil {
		return ContactRecord{}, err
	}
	if len(lookup.Contacts) == 0 {
		return ContactRecord{}, ErrContactUnavailable
	}
	return lookup.Contacts[0], nil
}

// DecodeContactsLookup parses one CGI 182 reply for 1 or 2 requested contacts.
func DecodeContactsLookup(input []byte, requested []string) (ContactLookup, error) {
	if len(requested) == 0 || len(requested) > 2 {
		return ContactLookup{}, errors.New("supported contact batch is 1 or 2 identities")
	}
	if len(input) > 16<<20 {
		return ContactLookup{}, errors.New("contact response exceeds bound")
	}
	fields, err := protobuf.Decode(input)
	if err != nil {
		return ContactLookup{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return ContactLookup{}, err
	}
	if err := checkCode("contact", code); err != nil {
		return ContactLookup{}, err
	}
	declared, err := protobuf.Scalar(fields, 2)
	if err != nil {
		return ContactLookup{}, err
	}
	var slots [][]byte
	var results []int32
	for _, field := range fields {
		switch field.Number {
		case 3:
			if field.Value.Type != protobuf.BytesValue {
				return ContactLookup{}, errors.New("invalid contact slot")
			}
			slots = append(slots, field.Value.Bytes)
		case 4:
			switch field.Value.Type {
			case protobuf.VarintValue:
				result, err := signed32(field.Value.Varint)
				if err != nil {
					return ContactLookup{}, err
				}
				results = append(results, result)
			case protobuf.BytesValue:
				offset := 0
				for offset < len(field.Value.Bytes) {
					value, err := protobuf.ReadVarint(field.Value.Bytes, &offset)
					if err != nil {
						return ContactLookup{}, err
					}
					result, err := signed32(value)
					if err != nil {
						return ContactLookup{}, err
					}
					results = append(results, result)
				}
			default:
				return ContactLookup{}, errors.New("invalid contact result")
			}
		}
	}
	if declared != uint64(len(slots)) || len(slots) > len(requested) {
		return ContactLookup{}, errors.New("contact count mismatch")
	}
	if len(results) != 0 && len(results) != len(requested) {
		return ContactLookup{}, errors.New("contact result count mismatch")
	}
	want := make(map[string]struct{}, len(requested))
	for _, u := range requested {
		want[u] = struct{}{}
	}
	aligned := len(slots) == len(requested) && len(results) == len(requested)
	seen := make(map[string]struct{}, len(slots))
	type indexedRecord struct {
		index  int
		record ContactRecord
	}
	var entries []indexedRecord
	omittedUnavailable := false
	for index, raw := range slots {
		rawFields, err := protobuf.Decode(raw)
		if err != nil {
			return ContactLookup{}, err
		}
		identity, present, err := protobuf.OptionalData(rawFields, 1)
		if err != nil {
			return ContactLookup{}, err
		}
		if present && len(identity) == 0 && aligned && results[index] == 1 {
			omittedUnavailable = true
			continue
		}
		record, err := decodeContactRecord(raw, rawFields)
		if err != nil {
			return ContactLookup{}, err
		}
		if _, ok := want[record.Username]; !ok {
			return ContactLookup{}, errors.New("unexpected contact identity")
		}
		if _, dup := seen[record.Username]; dup {
			return ContactLookup{}, errors.New("duplicate contact identity")
		}
		seen[record.Username] = struct{}{}
		entries = append(entries, indexedRecord{index: index, record: record})
	}
	if omittedUnavailable {
		for _, entry := range entries {
			if entry.index >= len(requested) || requested[entry.index] != entry.record.Username {
				return ContactLookup{}, errors.New("unavailable contact slot alignment mismatch")
			}
		}
	}
	contacts := make([]ContactRecord, 0, len(entries))
	for _, entry := range entries {
		contacts = append(contacts, entry.record)
	}
	return ContactLookup{Contacts: contacts, Results: results}, nil
}

// DecodeContactRecord parses one raw ModContact payload (from CGI 182 or
// NewSync commands 2 and 17).
func DecodeContactRecord(raw []byte) (ContactRecord, error) {
	fields, err := protobuf.Decode(raw)
	if err != nil {
		return ContactRecord{}, err
	}
	return decodeContactRecord(raw, fields)
}

// DecodeDeletedContact parses one NewSync DelContact (command 4) payload.
func DecodeDeletedContact(payload []byte) (string, error) {
	fields, err := protobuf.Decode(payload)
	if err != nil {
		return "", err
	}
	rawUser, err := protobuf.Data(fields, 1)
	if err != nil {
		return "", err
	}
	nested, err := protobuf.Decode(rawUser)
	if err != nil {
		return "", err
	}
	userBytes, err := protobuf.Data(nested, 1)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(userBytes) {
		return "", errors.New("invalid deleted contact identity")
	}
	username := string(userBytes)
	if username == "" || len(username) > 512 {
		return "", errors.New("invalid deleted contact identity")
	}
	for _, r := range username {
		if unicode.IsControl(r) {
			return "", errors.New("invalid deleted contact identity")
		}
	}
	for _, number := range []uint32{2, 3} {
		value, err := protobuf.Optional(fields, number)
		if err != nil {
			return "", err
		}
		if value != nil {
			if value.Type != protobuf.VarintValue || value.Varint > math.MaxUint32 {
				return "", errors.New("invalid delete contact metadata")
			}
		}
	}
	return username, nil
}

// InitContactsRequest builds one CGI 851 initcontact bootstrap request.
func InitContactsRequest(ownUsername string, contactSequence, roomSequence uint32) ([]byte, error) {
	user, err := text(ownUsername, maxContactIdentityBytes, false)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, user),
		protobuf.Uint(2, uint64(contactSequence)),
		protobuf.Uint(3, uint64(roomSequence)),
	)
}

// DecodeInitContacts parses one CGI 851 initcontact response page.
func DecodeInitContacts(input []byte) (InitContactPage, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return InitContactPage{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return InitContactPage{}, err
	}
	if err := checkCode("contact_bootstrap", code); err != nil {
		return InitContactPage{}, err
	}
	optU32 := func(number uint32) (uint32, error) {
		val, err := protobuf.Optional(fields, number)
		if err != nil {
			return 0, err
		}
		if val == nil {
			return 0, nil
		}
		if val.Type != protobuf.VarintValue || val.Varint > math.MaxUint32 {
			return 0, errors.New("invalid contact cursor field")
		}
		return uint32(val.Varint), nil
	}
	contactSeq, err := optU32(2)
	if err != nil {
		return InitContactPage{}, err
	}
	roomSeq, err := optU32(3)
	if err != nil {
		return InitContactPage{}, err
	}
	moreFlag, err := optU32(4)
	if err != nil {
		return InitContactPage{}, err
	}
	seen := make(map[string]struct{})
	var usernames []string
	for _, field := range fields {
		if field.Number != 5 {
			continue
		}
		if field.Value.Type != protobuf.BytesValue || !utf8.Valid(field.Value.Bytes) {
			return InitContactPage{}, errors.New("invalid contact bootstrap identity")
		}
		user := string(field.Value.Bytes)
		if user == "" || len(user) > 512 || len(usernames) >= 10000 {
			return InitContactPage{}, errors.New("invalid contact bootstrap identity")
		}
		for _, r := range user {
			if unicode.IsControl(r) || unicode.IsSpace(r) {
				return InitContactPage{}, errors.New("invalid contact bootstrap identity")
			}
		}
		if _, dup := seen[user]; dup {
			return InitContactPage{}, errors.New("duplicate contact bootstrap identity")
		}
		seen[user] = struct{}{}
		usernames = append(usernames, user)
	}
	return InitContactPage{
		ContactSequence: contactSeq,
		RoomSequence:    roomSeq,
		More:            moreFlag != 0,
		Usernames:       usernames,
	}, nil
}

func decodeContactRecord(raw []byte, fields []protobuf.Field) (ContactRecord, error) {
	username, present, err := contactSKString(fields, 1)
	if err != nil || !present || username == "" {
		return ContactRecord{}, errors.New("contact has no identity")
	}
	nickname, _, err := contactSKString(fields, 2)
	if err != nil {
		return ContactRecord{}, err
	}
	remark, _, err := contactSKString(fields, 10)
	if err != nil {
		return ContactRecord{}, err
	}
	alias, _, err := contactDirectString(fields, 30)
	if err != nil {
		return ContactRecord{}, err
	}
	largeAvatar, _, err := contactDirectString(fields, 39)
	if err != nil {
		return ContactRecord{}, err
	}
	smallAvatar, _, err := contactDirectString(fields, 40)
	if err != nil {
		return ContactRecord{}, err
	}
	province, _, err := contactDirectString(fields, 19)
	if err != nil {
		return ContactRecord{}, err
	}
	city, _, err := contactDirectString(fields, 20)
	if err != nil {
		return ContactRecord{}, err
	}
	signature, _, err := contactDirectString(fields, 21)
	if err != nil {
		return ContactRecord{}, err
	}
	owner, _, err := contactDirectString(fields, 46)
	if err != nil {
		return ContactRecord{}, err
	}
	sex := contactOptionalUint32(fields, 5)
	// ModContact field 7 is BitMask (e.g. 0xffffffff) and field 8 is BitVal
	// (primary contact flags: 0x01 saved friend, 0x40 starred, etc.).
	bitMask := contactOptionalUint32(fields, 7)
	bitVal := contactOptionalUint32(fields, 8)
	return ContactRecord{
		Username:       username,
		Nickname:       nickname,
		Remark:         remark,
		Alias:          alias,
		LargeAvatarURL: largeAvatar,
		SmallAvatarURL: smallAvatar,
		Sex:            sex,
		BitMask:        bitMask,
		BitVal:         bitVal,
		Province:       province,
		City:           city,
		Signature:      signature,
		ChatRoomOwner:  owner,
		Raw:            append([]byte(nil), raw...),
	}, nil
}

func contactOptionalUint32(fields []protobuf.Field, number uint32) uint32 {
	val, err := protobuf.Optional(fields, number)
	if err != nil || val == nil || val.Type != protobuf.VarintValue {
		return 0
	}
	return uint32(val.Varint)
}

func contactSKString(fields []protobuf.Field, number uint32) (string, bool, error) {
	raw, present, err := protobuf.OptionalData(fields, number)
	if err != nil || !present {
		return "", present, err
	}
	nested, err := protobuf.Decode(raw)
	if err != nil {
		return "", true, err
	}
	value, _, err := protobuf.OptionalData(nested, 1)
	if err != nil {
		return "", true, err
	}
	if !utf8.Valid(value) {
		return "", true, errors.New("invalid contact text")
	}
	return string(value), true, nil
}

func contactDirectString(fields []protobuf.Field, number uint32) (string, bool, error) {
	value, present, err := protobuf.OptionalData(fields, number)
	if err != nil || !present {
		return "", present, err
	}
	if !utf8.Valid(value) {
		return "", true, errors.New("invalid contact text")
	}
	return string(value), true, nil
}

// ContactRemarkRequest builds the official oplog opcode 2 remark write from a
// complete raw ModContact snapshot. Unknown bytes and field order are preserved.
func ContactRemarkRequest(record ContactRecord, remark string) ([]byte, error) {
	if err := ValidateContactTarget(record.Username); err != nil {
		return nil, err
	}
	if err := ValidateContactRemark(remark); err != nil {
		return nil, err
	}
	fields, err := protobuf.Decode(record.Raw)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeContactRecord(record.Raw, fields)
	if err != nil || decoded.Username != record.Username {
		return nil, errors.New("contact identity mismatch")
	}
	for number := uint32(1); number <= 14; number++ {
		value, err := protobuf.Optional(fields, number)
		if err != nil || value == nil {
			return nil, errors.New("contact snapshot incomplete")
		}
	}
	if flags, err := protobuf.Scalar(fields, 7); err != nil || flags != math.MaxUint32 {
		return nil, errors.New("contact flags unresolved")
	}
	controlled, err := controlledContactFields(record.Raw)
	if err != nil || controlled[8] {
		return nil, errors.New("contact flags unresolved")
	}
	payload, err := replaceContactRemark(record.Raw, remark)
	if err != nil {
		return nil, err
	}
	return roomOplogRequest(2, payload)
}

// ValidateContactTarget checks the supported ordinary-contact identity form.
func ValidateContactTarget(username string) error {
	if username == "" || len(username) > maxContactIdentityBytes ||
		!utf8.ValidString(username) || strings.Contains(username, "@") {
		return errors.New("ordinary contact required")
	}
	for _, r := range username {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("ordinary contact required")
		}
	}
	return nil
}

// ValidateContactRemark checks a personal remark submitted with a contact write.
func ValidateContactRemark(remark string) error {
	if len(remark) > maxContactRemarkBytes || !utf8.ValidString(remark) ||
		strings.TrimSpace(remark) != remark {
		return errors.New("invalid contact remark")
	}
	for _, r := range remark {
		if unicode.IsControl(r) {
			return errors.New("invalid contact remark")
		}
	}
	return nil
}

func replaceContactRemark(raw []byte, remark string) ([]byte, error) {
	var payload []byte
	offset := 0
	for offset < len(raw) {
		start := offset
		tag, err := protobuf.ReadVarint(raw, &offset)
		if err != nil {
			return nil, err
		}
		number := tag >> 3
		switch tag & 7 {
		case 0:
			if _, err := protobuf.ReadVarint(raw, &offset); err != nil {
				return nil, err
			}
		case 1:
			offset += 8
		case 2:
			length, err := protobuf.ReadVarint(raw, &offset)
			if err != nil || length > uint64(len(raw)-offset) {
				return nil, errors.New("invalid contact snapshot")
			}
			offset += int(length)
		case 5:
			offset += 4
		default:
			return nil, errors.New("invalid contact snapshot")
		}
		if offset > len(raw) {
			return nil, errors.New("invalid contact snapshot")
		}
		switch number {
		case 10:
			payload = append(payload, protobuf.Bytes(10, protobuf.Bytes(1, []byte(remark)))...)
		case 11, 12:
			payload = append(payload, protobuf.Bytes(uint32(number), protobuf.Bytes(1, nil))...)
		default:
			payload = append(payload, raw[start:offset]...)
		}
	}
	return payload, nil
}

func controlledContactFields(raw []byte) (map[uint32]bool, error) {
	fields, err := protobuf.Decode(raw)
	if err != nil {
		return nil, err
	}
	controlsRaw, present, err := protobuf.OptionalData(fields, 89)
	if err != nil || !present {
		return map[uint32]bool{}, err
	}
	list, err := protobuf.Decode(controlsRaw)
	if err != nil {
		return nil, err
	}
	controls := 0
	ids := make(map[uint32]bool)
	for _, field := range list {
		if field.Number != 2 {
			continue
		}
		controls++
		if controls > 256 || field.Value.Type != protobuf.BytesValue {
			return nil, errors.New("invalid contact control")
		}
		info, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return nil, err
		}
		for _, number := range []uint32{1, 3} {
			value, err := protobuf.Optional(info, number)
			if err != nil {
				return nil, err
			}
			if value == nil {
				continue
			}
			if value.Type != protobuf.VarintValue || value.Varint > math.MaxUint32 {
				return nil, errors.New("invalid contact control")
			}
		}
		if value, err := protobuf.Optional(info, 2); err != nil {
			return nil, err
		} else if value != nil && value.Type != protobuf.VarintValue {
			return nil, errors.New("invalid contact control")
		}
		count := 0
		for _, nested := range info {
			if nested.Number != 4 {
				continue
			}
			count++
			if count > 256 || nested.Value.Type != protobuf.BytesValue {
				return nil, errors.New("invalid contact control")
			}
			entry, err := protobuf.Decode(nested.Value.Bytes)
			if err != nil {
				return nil, err
			}
			id, err := protobuf.Scalar(entry, 1)
			if err != nil || id > math.MaxUint32 || len(entry) != 1 || !allowedContactControl(uint32(id)) {
				return nil, errors.New("unsupported contact update control")
			}
			ids[uint32(id)] = true
		}
		if value, err := protobuf.Optional(info, 3); err != nil {
			return nil, err
		} else if value != nil && value.Varint != uint64(count) {
			return nil, errors.New("contact control count mismatch")
		}
	}
	if value, err := protobuf.Optional(list, 1); err != nil {
		return nil, err
	} else if value != nil && (value.Type != protobuf.VarintValue || value.Varint != uint64(controls)) {
		return nil, errors.New("contact control count mismatch")
	}
	return ids, nil
}

func allowedContactControl(id uint32) bool {
	switch id {
	case 8, 10, 11, 12, 27, 59, 60, 61, 62, 68, 83, 84, 87:
		return true
	default:
		return false
	}
}
