package wire

import (
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// ImageSendRequest builds CGI 110 uploadmsgimg for one uploaded image. The
// standard and thumbnail copies reference the same CDN file identifier and AES
// key as the primary upload; no separate original is advertised.
func ImageSendRequest(profile *DeviceProfile, uin uint32, ownUsername, destination, clientID string,
	aesKey []byte, standardMD5 string, standardBytes, thumbnailBytes, thumbnailWidth, thumbnailHeight uint32,
	fileID string) ([]byte, error) {
	if len(aesKey) != 16 {
		return nil, errors.New("invalid image AES key")
	}
	if !hex32Digits(standardMD5) {
		return nil, errors.New("invalid image MD5")
	}
	if standardBytes == 0 || thumbnailBytes == 0 ||
		thumbnailWidth == 0 || thumbnailHeight == 0 ||
		thumbnailWidth > 8192 || thumbnailHeight > 8192 ||
		standardBytes > math.MaxInt32 || thumbnailBytes > math.MaxInt32 {
		return nil, errors.New("invalid image dimensions")
	}
	own, err := text(ownUsername, 1024, false)
	if err != nil {
		return nil, err
	}
	dest, err := text(destination, 512, false)
	if err != nil {
		return nil, err
	}
	client, err := text(clientID, 4096, false)
	if err != nil {
		return nil, err
	}
	id, err := text(fileID, 8192, false)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	nested := func(value []byte) ([]byte, error) {
		return protobuf.Message(protobuf.Bytes(1, value))
	}
	clientField, err := nested(client)
	if err != nil {
		return nil, err
	}
	ownField, err := nested(own)
	if err != nil {
		return nil, err
	}
	destField, err := nested(dest)
	if err != nil {
		return nil, err
	}
	key := hex.EncodeToString(aesKey)
	digest := strings.ToLower(standardMD5)
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, clientField),
		protobuf.Bytes(3, ownField),
		protobuf.Bytes(4, destField),
		protobuf.Uint(5, uint64(thumbnailBytes)),
		protobuf.Uint(6, 0),
		protobuf.Uint(7, uint64(thumbnailBytes)),
		protobuf.Bytes(8, protobuf.Buffer(nil)),
		protobuf.Uint(9, 3),
		protobuf.Uint(11, 0),
		protobuf.Int32(12, 2),
		protobuf.Int32(13, 0),
		protobuf.Bytes(15, nil),
		protobuf.Bytes(16, id),
		protobuf.Bytes(17, []byte(key)),
		protobuf.Int32(18, 1),
		protobuf.Int32(19, 0),
		protobuf.Int32(20, int32(standardBytes)),
		protobuf.Bytes(21, id),
		protobuf.Int32(22, int32(thumbnailBytes)),
		protobuf.Int32(23, int32(thumbnailHeight)),
		protobuf.Int32(24, int32(thumbnailWidth)),
		protobuf.Bytes(25, []byte(key)),
		protobuf.Bytes(27, []byte(digest)),
		protobuf.Uint(28, 0),
		protobuf.Uint(30, 0),
		protobuf.Uint(36, 0),
		protobuf.Uint(41, 0),
	)
}

// DecodeImageSend parses a CGI 110 image-send reply. An accepted reply must
// correlate the client ID, sender and destination and carry a server ID.
func DecodeImageSend(input []byte, clientID, sender, destination string) (AppSendResult, error) {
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
	for _, number := range []uint32{2, 6, 7, 8, 9} {
		value, err := protobuf.Scalar(fields, number)
		if err != nil || value > math.MaxUint32 {
			return AppSendResult{}, errors.New("invalid image send response")
		}
	}
	nested := func(number uint32) (string, error) {
		raw, err := protobuf.Data(fields, number)
		if err != nil {
			return "", err
		}
		item, err := protobuf.Decode(raw)
		if err != nil {
			return "", err
		}
		value, err := protobuf.Data(item, 1)
		if err != nil {
			return "", err
		}
		if !utf8.Valid(value) {
			return "", errors.New("invalid image send correlation")
		}
		return string(value), nil
	}
	correlated := true
	for number, expected := range map[uint32]string{3: clientID, 4: sender, 5: destination} {
		value, err := nested(number)
		if err != nil {
			return AppSendResult{}, err
		}
		if value != expected {
			correlated = false
		}
	}
	serverID, err := protobuf.Scalar(fields, 10)
	if err != nil || serverID == 0 {
		return AppSendResult{}, errors.New("accepted image send has no server ID")
	}
	for _, number := range []uint32{11, 12, 13} {
		value, present, err := protobuf.OptionalData(fields, number)
		if err != nil {
			return AppSendResult{}, err
		}
		if present && !utf8.Valid(value) {
			return AppSendResult{}, errors.New("invalid image send response")
		}
	}
	id := stringifyUint(serverID)
	return AppSendResult{
		Accepted:        true,
		ServiceCode:     code,
		ServerMessageID: &id,
		ClientIDMatches: correlated,
	}, nil
}

func hex32Digits(value string) bool {
	if len(value) != 32 {
		return false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') {
			continue
		}
		return false
	}
	return true
}
