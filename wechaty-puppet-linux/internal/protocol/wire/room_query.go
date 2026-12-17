package wire

import (
	"errors"
	"math"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// RoomMember is one member returned by CGI 551 getchatroommemberdetail.
type RoomMember struct {
	Username        string
	Nickname        string
	RoomDisplayName string
	Flags           uint32
	Raw             []byte
}

// RoomRoster is one decoded CGI 551 getchatroommemberdetail reply.
type RoomRoster struct {
	RoomID           string
	Version          uint32
	Members          []RoomMember
	FullMemberIDs    []string
	HasFullMemberIDs bool
	Owner            string
	AdminIDs         []string
	HasAdminIDs      bool
}

// GroupDetail is one decoded CGI 223 getchatroominfodetail reply.
type GroupDetail struct {
	GroupID      string
	Version      uint32
	Announcement string
	Editor       string
	PublishedAt  uint32
	Status       uint32
	XML          string
}

// AvatarBytes is one raw avatar payload returned by CGI 123 batchgetheadimg.
type AvatarBytes struct {
	Username string
	Bytes    []byte
}

// RoomRosterRequest builds CGI 551 getchatroommemberdetail.
func RoomRosterRequest(profile *DeviceProfile, uin uint32, roomID string, version uint32) ([]byte, error) {
	if !strings.HasSuffix(roomID, "@chatroom") {
		return nil, errors.New("invalid room identity")
	}
	room, err := text(roomID, maxContactIdentityBytes, false)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, room),
		protobuf.Uint(3, uint64(version)),
	)
}

// DecodeRoomRoster parses CGI 551 getchatroommemberdetail.
func DecodeRoomRoster(input []byte, roomID string) (RoomRoster, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return RoomRoster{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return RoomRoster{}, err
	}
	if err := checkCode("room", code); err != nil {
		return RoomRoster{}, err
	}
	if echo, present, err := protobuf.OptionalData(fields, 2); err != nil {
		return RoomRoster{}, err
	} else if present && string(echo) != roomID {
		return RoomRoster{}, errors.New("foreign room reply")
	}
	versionRaw, err := protobuf.Scalar(fields, 3)
	if err != nil || versionRaw > math.MaxUint32 {
		return RoomRoster{}, errors.New("invalid room version")
	}
	memberDataRaw, err := protobuf.Data(fields, 4)
	if err != nil {
		return RoomRoster{}, err
	}
	memberData, err := protobuf.Decode(memberDataRaw)
	if err != nil {
		return RoomRoster{}, err
	}
	var members []RoomMember
	seen := make(map[string]struct{})
	for _, field := range memberData {
		if field.Number != 2 {
			continue
		}
		if field.Value.Type != protobuf.BytesValue {
			return RoomRoster{}, errors.New("invalid member field")
		}
		mFields, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return RoomRoster{}, err
		}
		userRaw, err := protobuf.Data(mFields, 1)
		if err != nil || !utf8.Valid(userRaw) || len(userRaw) == 0 {
			return RoomRoster{}, errors.New("invalid member identity")
		}
		username := string(userRaw)
		if _, dup := seen[username]; dup {
			return RoomRoster{}, errors.New("duplicate member identity")
		}
		seen[username] = struct{}{}
		nick, _, err := contactDirectString(mFields, 2)
		if err != nil {
			return RoomRoster{}, err
		}
		display, _, err := contactDirectString(mFields, 3)
		if err != nil {
			return RoomRoster{}, err
		}
		flagsRaw, err := protobuf.Scalar(mFields, 6)
		if err != nil || flagsRaw > math.MaxUint32 {
			return RoomRoster{}, errors.New("invalid member flags")
		}
		members = append(members, RoomMember{
			Username:        username,
			Nickname:        nick,
			RoomDisplayName: display,
			Flags:           uint32(flagsRaw),
			Raw:             append([]byte(nil), field.Value.Bytes...),
		})
	}
	if countVal, err := protobuf.Optional(memberData, 1); err != nil {
		return RoomRoster{}, err
	} else if countVal != nil {
		if countVal.Type != protobuf.VarintValue || countVal.Varint != uint64(len(members)) {
			return RoomRoster{}, errors.New("member count mismatch")
		}
	}

	var fullIDs []string
	fullSeen := make(map[string]struct{})
	for _, field := range fields {
		if field.Number != 7 {
			continue
		}
		if field.Value.Type != protobuf.BytesValue {
			return RoomRoster{}, errors.New("invalid full member identity")
		}
		nested, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return RoomRoster{}, err
		}
		rawName, err := protobuf.Data(nested, 1)
		if err != nil || !utf8.Valid(rawName) {
			return RoomRoster{}, errors.New("invalid full member identity")
		}
		name := string(rawName)
		if name == "" || len(name) > 256 || len(fullIDs) >= 10000 {
			return RoomRoster{}, errors.New("invalid full member identity")
		}
		for _, r := range name {
			if unicode.IsControl(r) || unicode.IsSpace(r) {
				return RoomRoster{}, errors.New("invalid full member identity")
			}
		}
		if _, dup := fullSeen[name]; dup {
			return RoomRoster{}, errors.New("duplicate full member identity")
		}
		fullSeen[name] = struct{}{}
		fullIDs = append(fullIDs, name)
	}
	hasFull := false
	if fullCount, err := protobuf.Optional(fields, 6); err != nil {
		return RoomRoster{}, err
	} else if fullCount != nil {
		if fullCount.Type != protobuf.VarintValue || fullCount.Varint > math.MaxUint32 || int(fullCount.Varint) != len(fullIDs) {
			return RoomRoster{}, errors.New("full member count mismatch")
		}
		hasFull = true
	} else if len(fullIDs) != 0 {
		return RoomRoster{}, errors.New("missing full member count")
	}

	adminCtrl := uint32(0)
	if val, err := protobuf.Optional(fields, 8); err != nil {
		return RoomRoster{}, err
	} else if val != nil {
		if val.Type != protobuf.VarintValue || val.Varint > math.MaxUint32 {
			return RoomRoster{}, errors.New("invalid administrator control")
		}
		adminCtrl = uint32(val.Varint)
	}
	var adminIDs []string
	adminSeen := make(map[string]struct{})
	adminCount := 0
	for _, field := range fields {
		if field.Number != 9 {
			continue
		}
		adminCount++
		if adminCount > 10000 || field.Value.Type != protobuf.BytesValue {
			return RoomRoster{}, errors.New("invalid administrator identity")
		}
		nested, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return RoomRoster{}, err
		}
		rawName, _, err := protobuf.OptionalData(nested, 1)
		if err != nil || !utf8.Valid(rawName) {
			return RoomRoster{}, errors.New("invalid administrator identity")
		}
		name := string(rawName)
		if name == "" {
			continue
		}
		if len(name) > 256 {
			return RoomRoster{}, errors.New("invalid administrator identity")
		}
		for _, r := range name {
			if unicode.IsControl(r) || unicode.IsSpace(r) {
				return RoomRoster{}, errors.New("invalid administrator identity")
			}
		}
		if _, dup := adminSeen[name]; dup {
			return RoomRoster{}, errors.New("duplicate administrator identity")
		}
		adminSeen[name] = struct{}{}
		adminIDs = append(adminIDs, name)
	}
	owner, _, err := contactDirectString(fields, 5)
	if err != nil {
		return RoomRoster{}, err
	}
	return RoomRoster{
		RoomID:           roomID,
		Version:          uint32(versionRaw),
		Members:          members,
		FullMemberIDs:    fullIDs,
		HasFullMemberIDs: hasFull,
		Owner:            owner,
		AdminIDs:         adminIDs,
		HasAdminIDs:      adminCtrl != 0,
	}, nil
}

// GroupDetailRequest builds CGI 223 getchatroominfodetail.
func GroupDetailRequest(profile *DeviceProfile, uin uint32, groupID string) ([]byte, error) {
	if !strings.HasSuffix(groupID, "@chatroom") || len(groupID) <= len("@chatroom") {
		return nil, errors.New("invalid group identity")
	}
	group, err := text(groupID, maxContactIdentityBytes, false)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, group),
	)
}

// DecodeGroupDetail parses CGI 223 getchatroominfodetail.
func DecodeGroupDetail(input []byte, groupID string) (GroupDetail, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return GroupDetail{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return GroupDetail{}, err
	}
	if err := checkCode("group_detail", code); err != nil {
		return GroupDetail{}, err
	}
	optText := func(number uint32) (string, error) {
		raw, present, err := protobuf.OptionalData(fields, number)
		if err != nil || !present {
			return "", err
		}
		if !utf8.Valid(raw) {
			return "", errors.New("invalid group detail text")
		}
		return string(raw), nil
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
			return 0, errors.New("invalid group detail number")
		}
		return uint32(val.Varint), nil
	}
	announcement, err := optText(2)
	if err != nil {
		return GroupDetail{}, err
	}
	version, err := optU32(3)
	if err != nil {
		return GroupDetail{}, err
	}
	editor, err := optText(4)
	if err != nil {
		return GroupDetail{}, err
	}
	publishedAt, err := optU32(5)
	if err != nil {
		return GroupDetail{}, err
	}
	status, err := optU32(6)
	if err != nil {
		return GroupDetail{}, err
	}
	xmlText, err := optText(12)
	if err != nil {
		return GroupDetail{}, err
	}
	return GroupDetail{
		GroupID:      groupID,
		Version:      version,
		Announcement: announcement,
		Editor:       editor,
		PublishedAt:  publishedAt,
		Status:       status,
		XML:          xmlText,
	}, nil
}

// AvatarBatchRequest builds CGI 123 batchgetheadimg for 1 or 2 usernames.
func AvatarBatchRequest(profile *DeviceProfile, uin uint32, usernames []string) ([]byte, error) {
	if len(usernames) == 0 || len(usernames) > 2 {
		return nil, errors.New("supported avatar batch is 1 or 2 identities")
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
			return nil, errors.New("duplicate avatar identity")
		}
		seen[username] = struct{}{}
		parts = append(parts, protobuf.Bytes(3, protobuf.Bytes(1, user)))
	}
	return protobuf.Message(parts...)
}

// DecodeAvatars parses CGI 123 batchgetheadimg replies.
func DecodeAvatars(input []byte, requested []string) ([]AvatarBytes, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return nil, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return nil, err
	}
	if err := checkCode("avatar", code); err != nil {
		return nil, err
	}
	want := make(map[string]struct{}, len(requested))
	for _, u := range requested {
		want[u] = struct{}{}
	}
	var out []AvatarBytes
	seen := make(map[string]struct{}, len(requested))
	for _, field := range fields {
		if field.Number != 3 {
			continue
		}
		if field.Value.Type != protobuf.BytesValue {
			return nil, errors.New("invalid avatar item")
		}
		pair, err := protobuf.Decode(field.Value.Bytes)
		if err != nil {
			return nil, err
		}
		username, present, err := contactSKString(pair, 2)
		if err != nil || !present || username == "" {
			return nil, errors.New("missing avatar identity")
		}
		if _, ok := want[username]; !ok {
			return nil, errors.New("foreign avatar identity")
		}
		if _, dup := seen[username]; dup {
			return nil, errors.New("duplicate avatar identity")
		}
		seen[username] = struct{}{}
		bufRaw, err := protobuf.Data(pair, 1)
		if err != nil {
			return nil, err
		}
		data, err := protobuf.Unbuffer(bufRaw)
		if err != nil {
			return nil, err
		}
		if len(data) == 0 || len(data) > 2<<20 {
			return nil, errors.New("avatar bytes outside limit")
		}
		out = append(out, AvatarBytes{Username: username, Bytes: data})
	}
	declared, err := protobuf.Scalar(fields, 2)
	if err != nil || declared != uint64(len(out)) || len(out) > len(requested) {
		return nil, errors.New("avatar count mismatch")
	}
	return out, nil
}

// ValidateAvatarURL checks an advertised WeChat avatar URL against the exact
// upstream allowlist of avatar hosts and URL constraints.
func ValidateAvatarURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("avatar source invalid")
	}
	if (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.Fragment != "" || u.Port() != "" {
		return nil, errors.New("avatar source not allowed")
	}
	switch u.Hostname() {
	case "wx.qlogo.cn", "mmhead.c2c.wechat.com", "mmhead.hk.wechat.com", "wework.qpic.cn":
		return u, nil
	default:
		return nil, errors.New("avatar source not allowed")
	}
}
