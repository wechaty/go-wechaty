package wire

import (
	"errors"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// RecallResult is one decoded CGI 594 message-recall reply.
type RecallResult struct {
	Accepted    bool
	ServiceCode int32
}

// RecallRequest builds the one-shot CGI 594 revokemsg request for an exact own
// message. The server correlation ID is peer_time_localID.
func RecallRequest(profile *DeviceProfile, uin uint32, ownUsername, peer, serverID string, localID, createTime uint32) ([]byte, error) {
	if err := validRecallIdentity(ownUsername, 256); err != nil {
		return nil, err
	}
	if err := validRecallIdentity(peer, 512); err != nil {
		return nil, err
	}
	server, err := canonicalServerID(serverID)
	if err != nil {
		return nil, err
	}
	if localID == 0 || createTime == 0 {
		return nil, errors.New("invalid recall source")
	}
	clientID := recallClientID(peer, localID, createTime)
	if len(clientID) > 1024 || !utf8.ValidString(clientID) {
		return nil, errors.New("invalid recall client ID")
	}
	base, err := BaseRequest(profile, uin, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, []byte(clientID)),
		protobuf.Uint(3, uint64(localID)),
		protobuf.Uint(4, uint64(createTime)),
		protobuf.Uint(5, 0),
		protobuf.Bytes(6, []byte(ownUsername)),
		protobuf.Bytes(7, []byte(peer)),
		protobuf.Uint(8, 0),
		protobuf.Uint(9, server),
	)
}

// DecodeRecall parses a CGI 594 reply. Only an initialized zero base code is an
// acceptance; optional reply strings carry no target identity.
func DecodeRecall(input []byte) (RecallResult, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return RecallResult{}, err
	}
	baseRaw, err := protobuf.Data(fields, 1)
	if err != nil {
		return RecallResult{}, err
	}
	base, err := protobuf.Decode(baseRaw)
	if err != nil {
		return RecallResult{}, err
	}
	raw, err := protobuf.Scalar(base, 1)
	if err != nil {
		return RecallResult{}, err
	}
	code, err := signed32(raw)
	if err != nil {
		return RecallResult{}, errors.New("invalid recall response status")
	}
	for _, number := range []uint32{2, 3} {
		if _, _, err := protobuf.OptionalData(fields, number); err != nil {
			return RecallResult{}, err
		}
	}
	return RecallResult{Accepted: code == 0, ServiceCode: code}, nil
}

func validRecallIdentity(value string, max int) error {
	if value == "" || len(value) > max || !utf8.ValidString(value) {
		return errors.New("invalid recall identity")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.New("invalid recall identity")
		}
	}
	return nil
}

func canonicalServerID(value string) (uint64, error) {
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil || parsed == 0 || strconv.FormatUint(parsed, 10) != value {
		return 0, errors.New("invalid recall server identity")
	}
	return parsed, nil
}

func recallClientID(peer string, localID, createTime uint32) string {
	return peer + "_" + strconv.FormatUint(uint64(createTime), 10) + "_" +
		strconv.FormatUint(uint64(localID), 10)
}
