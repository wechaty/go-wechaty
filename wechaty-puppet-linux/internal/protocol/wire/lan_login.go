package wire

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/netip"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

const (
	// LANUploadCGI is the prelogin CGI that uploads local LAN IPv4 listener
	// addresses when WeChat triggers a QR login LAN risk challenge.
	LANUploadCGI  uint16 = 22312
	LANUploadPath        = "/cgi-bin/micromsg-bin/extdeviceuploadlaninfo"

	maxLANIdentifierBytes = 4096
	maxLANAddresses       = 64
	maxLANResponseBytes   = 16384
	maxLANTokenBytes      = 4096
)

// LANUploadRequest encodes CGI 22312 extdeviceuploadlaninfo.
func LANUploadRequest(device *DeviceProfile, identifier []byte, addresses []netip.Addr, port uint16, random [16]byte) ([]byte, error) {
	if device == nil {
		return nil, errors.New("wire: nil device profile")
	}
	if len(identifier) == 0 || len(identifier) > maxLANIdentifierBytes {
		return nil, errors.New("wire: invalid login identifier")
	}
	if len(addresses) == 0 || len(addresses) > maxLANAddresses || port == 0 {
		return nil, errors.New("wire: invalid LAN address list")
	}
	entries := make([][]byte, 0, len(addresses))
	for _, addr := range addresses {
		if !addr.Is4() {
			return nil, errors.New("wire: LAN upload requires IPv4 addresses")
		}
		entry, err := protobuf.Message(
			protobuf.Bytes(1, []byte(addr.String())),
			protobuf.Uint(2, uint64(port)),
		)
		if err != nil {
			return nil, err
		}
		entries = append(entries, protobuf.Bytes(1, entry))
	}
	listMsg, err := protobuf.Message(entries...)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(device, 0, 0)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, listMsg),
		protobuf.Bytes(3, identifier),
		protobuf.Bytes(4, protobuf.Buffer(random[:])),
	)
}

// DecodeLANUploadResponse decodes CGI 22312 and returns the UTF-8 LAN token.
func DecodeLANUploadResponse(input []byte) ([]byte, error) {
	if len(input) > maxLANResponseBytes {
		return nil, errors.New("wire: LAN upload response too large")
	}
	fields, err := protobuf.Decode(input)
	if err != nil {
		return nil, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, errors.New("wire: LAN upload rejected")
	}
	token, err := protobuf.Data(fields, 2)
	if err != nil {
		return nil, err
	}
	if len(token) == 0 || len(token) > maxLANTokenBytes || !utf8.Valid(token) {
		return nil, errors.New("wire: invalid LAN token")
	}
	return append([]byte(nil), token...), nil
}

// EncodeLANReplyFrame builds the mars::lan_cs length-prefixed JSON reply frame
// sent to the phone over the temporary local LAN TCP listener.
func EncodeLANReplyFrame(token []byte) ([]byte, error) {
	if len(token) == 0 || len(token) > maxLANTokenBytes || !utf8.Valid(token) {
		return nil, errors.New("wire: invalid LAN token")
	}
	body, err := json.Marshal(struct {
		Scene string `json:"scene"`
		Token string `json:"token"`
	}{
		Scene: "xwechat",
		Token: string(token),
	})
	if err != nil {
		return nil, err
	}
	totalLen := len(body) + 4
	frame := make([]byte, totalLen)
	binary.BigEndian.PutUint32(frame[:4], uint32(totalLen))
	copy(frame[4:], body)
	for i := range body {
		body[i] = 0
	}
	return frame, nil
}
