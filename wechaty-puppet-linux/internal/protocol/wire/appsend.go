package wire

import (
	"errors"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// AppSendResult is one decoded CGI 222 app-message send reply.
type AppSendResult struct {
	Accepted        bool
	ServiceCode     int32
	ServerMessageID *string
	ClientIDMatches bool
}

// AppSendRequest builds CGI 222 sendappmsg for a pre-rendered app message (subtype 5).
func AppSendRequest(profile *DeviceProfile, uin uint32, ownUsername, destination, content, clientID string, createdAt uint32) ([]byte, error) {
	return appSendRequest(profile, uin, ownUsername, destination, content, clientID, createdAt, 5, "", 256, false)
}

// AppSendRequestWithType builds CGI 222 sendappmsg with an explicit AppMsg subtype
// (for example subtype 3 song card or subtype 76 music-video card).
func AppSendRequestWithType(profile *DeviceProfile, uin uint32, ownUsername, destination, content, clientID string, createdAt, appType uint32) ([]byte, error) {
	return appSendRequest(profile, uin, ownUsername, destination, content, clientID, createdAt, appType, "", 512, false)
}

// FileSendRequest builds CGI 222 for one uploaded ordinary file. outerMD5 is
// the plaintext file MD5 and is carried outside the app message.
func FileSendRequest(profile *DeviceProfile, uin uint32, ownUsername, destination, content, clientID, outerMD5 string, createdAt uint32) ([]byte, error) {
	return FileSendRequestWithSize(profile, uin, ownUsername, destination, content, clientID, outerMD5, createdAt, false)
}

// FileSendRequestWithSize builds CGI 222 for one uploaded file, setting outer
// field 6 = 7 when largeFile is true (> 25 MiB) per upstream media_send.rs.
func FileSendRequestWithSize(profile *DeviceProfile, uin uint32, ownUsername, destination, content, clientID, outerMD5 string, createdAt uint32, largeFile bool) ([]byte, error) {
	if len(outerMD5) != 32 {
		return nil, errors.New("invalid file MD5")
	}
	for i := 0; i < len(outerMD5); i++ {
		b := outerMD5[i]
		if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') {
			continue
		}
		return nil, errors.New("invalid file MD5")
	}
	return appSendRequest(profile, uin, ownUsername, destination, content, clientID, createdAt, 6, strings.ToLower(outerMD5), 512, largeFile)
}

func appSendRequest(profile *DeviceProfile, uin uint32, ownUsername, destination, content, clientID string, createdAt uint32, appType uint32, outerMD5 string, destinationMax int, largeFile bool) ([]byte, error) {
	if createdAt == 0 {
		return nil, errors.New("invalid app send timestamp")
	}
	own, err := text(ownUsername, 256, false)
	if err != nil {
		return nil, err
	}
	dest, err := text(destination, destinationMax, false)
	if err != nil {
		return nil, err
	}
	body, err := text(content, 256*1024, false)
	if err != nil {
		return nil, err
	}
	id, err := text(clientID, 1024, false)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	app, err := protobuf.Message(
		protobuf.Bytes(1, own),
		protobuf.Bytes(2, nil),
		protobuf.Uint(3, 0),
		protobuf.Bytes(4, dest),
		protobuf.Uint(5, uint64(appType)),
		protobuf.Bytes(6, body),
		protobuf.Uint(7, uint64(createdAt)),
		protobuf.Bytes(8, id),
		protobuf.Int32(10, 1),
		protobuf.Bytes(13, nil),
		protobuf.Bytes(14, nil),
		protobuf.Bytes(15, nil),
	)
	if err != nil {
		return nil, err
	}
	fields := [][]byte{
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, app),
	}
	if outerMD5 != "" {
		fields = append(fields, protobuf.Bytes(5, []byte(outerMD5)))
	}
	if largeFile {
		fields = append(fields, protobuf.Uint(6, 7))
	}
	fields = append(fields,
		protobuf.Uint(9, 0),
		protobuf.Uint(10, 0),
		protobuf.Uint(11, 2),
	)
	return protobuf.Message(fields...)
}

// DecodeAppSend parses a CGI 222 response. A non-zero service code is a
// verified rejection; an accepted reply must carry a server message ID.
func DecodeAppSend(input []byte, clientID string) (AppSendResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return AppSendResult{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return AppSendResult{}, err
	}
	if code != 0 {
		return AppSendResult{ServiceCode: code}, nil
	}
	for _, number := range []uint32{5, 7} {
		value, err := protobuf.Scalar(fields, number)
		if err != nil || value > math.MaxUint32 {
			return AppSendResult{}, errors.New("invalid app send response")
		}
	}
	serverID, err := protobuf.Scalar(fields, 9)
	if err != nil || serverID == 0 {
		return AppSendResult{}, errors.New("accepted app send has no server ID")
	}
	matches := false
	for _, number := range []uint32{2, 3, 4, 6, 10, 11, 13} {
		value, present, err := protobuf.OptionalData(fields, number)
		if err != nil {
			return AppSendResult{}, err
		}
		if !present {
			continue
		}
		if !utf8.Valid(value) {
			return AppSendResult{}, errors.New("invalid app send correlation")
		}
		if string(value) == clientID {
			matches = true
		}
	}
	value := stringifyUint(serverID)
	return AppSendResult{
		Accepted:        true,
		ServerMessageID: &value,
		ClientIDMatches: matches,
	}, nil
}
