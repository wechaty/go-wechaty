package wire

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

const (
	maxFriendQueryBytes   = 512
	maxFriendTicketBytes  = 65536
	maxFriendMessageBytes = 4096
)

// FriendSearchResult is one direct WeChat-ID discovery match. Ticket is private
// account material and must not be logged or exposed to callers.
type FriendSearchResult struct {
	Username string
	Ticket   string
	Scene    uint32
}

// FriendSearchRequest builds the CGI 106 searchcontact request.
func FriendSearchRequest(profile *DeviceProfile, uin uint32, query string) ([]byte, error) {
	if err := validFriendText(query, maxFriendQueryBytes, false); err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, protobuf.Bytes(1, []byte(query))),
		protobuf.Uint(6, 1),
	)
}

// DecodeFriendSearch parses a CGI 106 reply. A non-zero service code is a
// rejected search, not an empty result.
func DecodeFriendSearch(input []byte) (FriendSearchResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return FriendSearchResult{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return FriendSearchResult{}, err
	}
	if err := checkCode("contact", code); err != nil {
		return FriendSearchResult{}, err
	}
	nameRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		return FriendSearchResult{}, err
	}
	name, err := protobuf.Decode(nameRaw)
	if err != nil {
		return FriendSearchResult{}, err
	}
	usernameRaw, err := protobuf.Data(name, 1)
	if err != nil {
		return FriendSearchResult{}, err
	}
	if !utf8.Valid(usernameRaw) {
		return FriendSearchResult{}, errors.New("invalid contact search result")
	}
	username := string(usernameRaw)
	if err := validFriendText(username, maxFriendQueryBytes, false); err != nil {
		return FriendSearchResult{}, err
	}
	ticketRaw, present, err := protobuf.OptionalData(fields, 30)
	if err != nil {
		return FriendSearchResult{}, err
	}
	ticket := ""
	if present {
		if !utf8.Valid(ticketRaw) || len(ticketRaw) > maxFriendTicketBytes {
			return FriendSearchResult{}, errors.New("invalid contact ticket")
		}
		ticket = string(ticketRaw)
	}
	return FriendSearchResult{Username: username, Ticket: ticket, Scene: 3}, nil
}

// FriendAddRequest builds the CGI 137 verifyuser operation for an outgoing
// verification request.
func FriendAddRequest(profile *DeviceProfile, uin uint32, username, ticket, message string, scene uint32) ([]byte, error) {
	if err := validFriendIdentity(username); err != nil {
		return nil, err
	}
	if err := validFriendText(ticket, maxFriendTicketBytes, false); err != nil {
		return nil, err
	}
	if err := validFriendText(message, maxFriendMessageBytes, true); err != nil {
		return nil, err
	}
	if scene == 0 {
		return nil, errors.New("invalid contact scene")
	}
	user, err := protobuf.Message(
		protobuf.Bytes(1, []byte(username)),
		protobuf.Bytes(2, []byte(ticket)),
	)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Uint(2, 2),
		protobuf.Uint(3, 1),
		protobuf.Bytes(4, user),
		protobuf.Bytes(5, []byte(message)),
		protobuf.Uint(6, 1),
		protobuf.Bytes(7, protobuf.Varint(uint64(scene))),
	)
}

// AcceptFriendRequest builds the CGI 137 verifyuser operation for accepting an
// incoming verification ticket. The greeting is empty by protocol.
func AcceptFriendRequest(profile *DeviceProfile, uin uint32, username, ticket string, scene uint32) ([]byte, error) {
	if err := validFriendIdentity(username); err != nil {
		return nil, err
	}
	if err := validFriendText(ticket, maxFriendTicketBytes, false); err != nil {
		return nil, err
	}
	if scene == 0 {
		return nil, errors.New("invalid contact scene")
	}
	user, err := protobuf.Message(
		protobuf.Bytes(1, []byte(username)),
		protobuf.Bytes(3, []byte(ticket)),
	)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Uint(2, 3),
		protobuf.Uint(3, 1),
		protobuf.Bytes(4, user),
		protobuf.Bytes(5, nil),
		protobuf.Uint(6, 1),
		protobuf.Bytes(7, protobuf.Varint(uint64(scene))),
	)
}

// DecodeFriendAdd parses a CGI 137 reply. A non-zero service code is a definite
// rejection.
func DecodeFriendAdd(input []byte) error {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return err
	}
	return checkCode("contact", code)
}

func validFriendIdentity(username string) error {
	if err := validFriendText(username, maxFriendQueryBytes, false); err != nil {
		return err
	}
	identity := strings.TrimSuffix(username, "@stranger")
	if identity == "" || strings.Contains(identity, "@") {
		return errors.New("ordinary contact required")
	}
	for _, r := range identity {
		if unicode.IsSpace(r) {
			return errors.New("ordinary contact required")
		}
	}
	return nil
}

func validFriendText(value string, max int, empty bool) error {
	if (!empty && strings.TrimSpace(value) == "") || len(value) > max || !utf8.ValidString(value) {
		return errors.New("invalid contact input")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.New("invalid contact input")
		}
	}
	return nil
}
