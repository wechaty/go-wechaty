package wire

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

const maxGroupAnnouncementRunes = 4000

var announcementXMLReplacer = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	`"`, "&quot;",
	"'", "&apos;",
)

// RoomClearAnnouncementRequest builds the empty-announcement write (CGI 993).
func RoomClearAnnouncementRequest(profile *DeviceProfile, uin uint32, ownUsername, roomID string) ([]byte, error) {
	if err := validRoomIdentity(ownUsername); err != nil {
		return nil, err
	}
	if err := validGroupIdentity(roomID); err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, []byte(roomID)),
		protobuf.Bytes(3, nil),
		protobuf.Bytes(5, nil),
		protobuf.Uint(8, 1),
	)
}

// RoomSetAnnouncementRequest builds a non-empty CGI 993 announcement write
// verbatim from upstream group_mutation.rs:group_announcement_request.
func RoomSetAnnouncementRequest(profile *DeviceProfile, uin uint32, ownUsername, roomID, text string, editTime uint32, sourceID, dataID string) ([]byte, error) {
	if err := validRoomIdentity(ownUsername); err != nil {
		return nil, err
	}
	if err := validGroupIdentity(roomID); err != nil {
		return nil, err
	}
	if text == "" || strings.Trim(text, " \n\r") != text ||
		!utf8.ValidString(text) || utf8.RuneCountInString(text) > maxGroupAnnouncementRunes {
		return nil, errors.New("invalid_group_text")
	}
	for _, r := range text {
		if unicode.IsControl(r) && r != '\n' {
			return nil, errors.New("invalid_group_text")
		}
	}
	if !isLowerHex32(sourceID) || !isLowerHex32(dataID) {
		return nil, errors.New("invalid_group_operation")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	xml := "<group_notice_item><edittime>" + strconv.FormatUint(uint64(editTime), 10) +
		"</edittime><source><tousr>" + announcementXMLReplacer.Replace(roomID) +
		"</tousr><fromusr>" + announcementXMLReplacer.Replace(ownUsername) +
		"</fromusr><sourceid>" + sourceID +
		`</sourceid></source><datalist count="1"><dataitem datatype="1" dataid="` + dataID +
		`" htmlid="-1"><datadesc>` + announcementXMLReplacer.Replace(text) +
		"</datadesc></dataitem></datalist></group_notice_item>"
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, []byte(roomID)),
		protobuf.Bytes(3, []byte(text)),
		protobuf.Bytes(5, []byte(xml)),
		protobuf.Uint(6, 0),
		protobuf.Uint(8, 1),
	)
}

func isLowerHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < 32; i++ {
		b := s[i]
		if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')) {
			return false
		}
	}
	return true
}

// DecodeRoomClearAnnouncement parses the CGI 993 reply.
func DecodeRoomClearAnnouncement(input []byte) (RoomMutationResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return RoomMutationResult{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return RoomMutationResult{}, err
	}
	return RoomMutationResult{
		Accepted:    code == 0,
		ServiceCode: code,
		Uncertain:   code == -433,
	}, nil
}
