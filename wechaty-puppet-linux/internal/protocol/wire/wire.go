// Package wire implements the numbered protobuf messages used by the native
// login exchange.
package wire

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/mmtls"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// NativeClientVersion is the supported native client build.
const NativeClientVersion int32 = -227271398

// DeviceProfile is the native device identity used for login.
type DeviceProfile struct {
	DeviceID      []byte
	DeviceType    string
	ClientVersion int32
}

// NewDeviceProfile generates a device ID and validates the profile.
func NewDeviceProfile(deviceType string) (*DeviceProfile, error) {
	raw, err := nativecrypto.RandomBytes(16)
	if err != nil {
		return nil, err
	}
	id := []byte("l" + hex.EncodeToString(raw))[:16]
	p := &DeviceProfile{
		DeviceID:      append([]byte(nil), id...),
		DeviceType:    deviceType,
		ClientVersion: NativeClientVersion,
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// Validate checks the device profile bounds.
func (p *DeviceProfile) Validate() error {
	if p == nil || len(p.DeviceID) != 16 || p.DeviceType == "" || len(p.DeviceType) > 1024 || containsNUL(p.DeviceType) {
		return errors.New("invalid native device profile")
	}
	if p.ClientVersion != NativeClientVersion {
		return errors.New("unsupported native client version")
	}
	return nil
}

func containsNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return true
		}
	}
	return false
}

func text(value string, max int, empty bool) ([]byte, error) {
	if (!empty && value == "") || containsNUL(value) || len(value) > max {
		return nil, errors.New("invalid text input")
	}
	return []byte(value), nil
}

func signed32(value uint64) (int32, error) {
	code := int32(uint32(value))
	if value > 1<<32-1 && value != uint64(int64(code)) {
		return 0, errors.New("invalid signed int32")
	}
	return code, nil
}

// BaseRequest builds the common native request prefix.
func BaseRequest(profile *DeviceProfile, uin uint32, task uint32) ([]byte, error) {
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	deviceType, err := text(profile.DeviceType, 1024, false)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, []byte{0}),
		protobuf.Uint(2, uint64(uin)),
		protobuf.Bytes(3, profile.DeviceID),
		protobuf.Int32(4, profile.ClientVersion),
		protobuf.Bytes(5, deviceType),
		protobuf.Uint(6, uint64(task)),
	)
}

// QRRequest builds CGI 502 getloginqrcode.
func QRRequest(profile *DeviceProfile, computerName string) ([]byte, error) {
	base, err := BaseRequest(profile, 0, 0)
	if err != nil {
		return nil, err
	}
	random16, err := nativecrypto.RandomBytes(16)
	if err != nil {
		return nil, err
	}
	name, err := text(computerName, 255, false)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, protobuf.Buffer(random16)),
		protobuf.Uint(3, 0),
		protobuf.Bytes(4, name),
	)
}

// PollRequest builds CGI 503 checkloginqrcode.
func PollRequest(profile *DeviceProfile, identifier []byte) ([]byte, error) {
	if len(identifier) == 0 || len(identifier) > 4096 {
		return nil, errors.New("invalid login identifier")
	}
	base, err := BaseRequest(profile, 0, 0)
	if err != nil {
		return nil, err
	}
	random16, err := nativecrypto.RandomBytes(16)
	if err != nil {
		return nil, err
	}
	timestamp := (uint64(time.Now().UnixMilli()) & 0xffffffff) / 1000
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, protobuf.Buffer(random16)),
		protobuf.Bytes(3, identifier),
		protobuf.Uint(4, timestamp),
		protobuf.Uint(5, 0),
	)
}

// QRResponse is a decoded CGI 502 response.
type QRResponse struct {
	Image      []byte
	Identifier []byte
	NotifyKey  []byte
	Width      uint32
	Height     uint32
}

// ServiceRejected is a verified non-zero native service code.
type ServiceRejected struct {
	Service string
	Code    int32
}

func (e *ServiceRejected) Error() string {
	return fmt.Sprintf("native service %s rejected with code %d", e.Service, e.Code)
}

func checkCode(service string, code int32) error {
	if code != 0 {
		return &ServiceRejected{Service: service, Code: code}
	}
	return nil
}

// DecodeQR parses and validates a CGI 502 response.
func DecodeQR(input []byte) (QRResponse, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return QRResponse{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return QRResponse{}, err
	}
	if err := checkCode("qr_login", code); err != nil {
		return QRResponse{}, err
	}
	imageSection, err := protobuf.Data(fields, 2)
	if err != nil {
		return QRResponse{}, err
	}
	image, err := protobuf.Unbuffer(imageSection)
	if err != nil {
		return QRResponse{}, err
	}
	identifier, err := protobuf.Data(fields, 3)
	if err != nil {
		return QRResponse{}, err
	}
	if _, err := protobuf.Scalar(fields, 4); err != nil {
		return QRResponse{}, err
	}
	notifySection, err := protobuf.Data(fields, 5)
	if err != nil {
		return QRResponse{}, err
	}
	notifyKey, err := protobuf.Unbuffer(notifySection)
	if err != nil {
		return QRResponse{}, err
	}
	if len(identifier) == 0 || len(identifier) > 4096 || len(notifyKey) == 0 || len(notifyKey) > 1024 {
		return QRResponse{}, errors.New("invalid QR state")
	}
	if len(image) < 33 || string(image[:8]) != "\x89PNG\r\n\x1a\n" || string(image[12:16]) != "IHDR" {
		return QRResponse{}, errors.New("invalid QR image")
	}
	width := binary.BigEndian.Uint32(image[16:20])
	height := binary.BigEndian.Uint32(image[20:24])
	if width < 21 || width > 4096 || height < 21 || height > 4096 {
		return QRResponse{}, errors.New("QR image dimensions invalid")
	}
	return QRResponse{
		Image:      image,
		Identifier: append([]byte(nil), identifier...),
		NotifyKey:  notifyKey,
		Width:      width,
		Height:     height,
	}, nil
}

// PollResponse is a decoded CGI 503 notification.
type PollResponse struct {
	HasStatus    bool
	Status       uint32
	Credential3  []byte
	Credential4  []byte
	LANChallenge bool
}

// DecodePoll parses and decrypts a CGI 503 response.
func DecodePoll(input, notifyKey []byte) (PollResponse, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return PollResponse{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return PollResponse{}, err
	}
	if err := checkCode("login_poll", code); err != nil {
		return PollResponse{}, err
	}
	pkgRaw, ok, err := protobuf.OptionalData(fields, 3)
	if err != nil {
		return PollResponse{}, err
	}
	if !ok {
		return PollResponse{}, nil
	}
	pkg, err := protobuf.Decode(pkgRaw)
	if err != nil {
		return PollResponse{}, err
	}
	cipherSection, err := protobuf.Data(pkg, 1)
	if err != nil {
		return PollResponse{}, err
	}
	ciphertext, err := protobuf.Unbuffer(cipherSection)
	if err != nil {
		return PollResponse{}, err
	}
	if _, err := protobuf.Scalar(pkg, 2); err != nil {
		return PollResponse{}, err
	}
	plain, err := nativecrypto.CBCDecrypt(ciphertext, notifyKey)
	if err != nil {
		return PollResponse{}, err
	}
	notify, err := protobuf.Decode(plain)
	if err != nil {
		return PollResponse{}, err
	}
	lan := false
	riskRaw, ok, err := protobuf.OptionalData(notify, 17)
	if err != nil {
		return PollResponse{}, err
	}
	if ok {
		if len(riskRaw) > 4096 {
			return PollResponse{}, errors.New("login risk extension too large")
		}
		extensionRaw, err := protobuf.Unbuffer(riskRaw)
		if err != nil {
			return PollResponse{}, err
		}
		extension, err := protobuf.Decode(extensionRaw)
		if err != nil {
			return PollResponse{}, err
		}
		state, err := protobuf.Optional(extension, 1)
		if err != nil {
			return PollResponse{}, err
		}
		if state != nil {
			if state.Type != protobuf.VarintValue {
				return PollResponse{}, errors.New("invalid login risk state")
			}
			lan = state.Varint == 11
		}
	}
	status, err := protobuf.Scalar(notify, 2)
	if err != nil {
		return PollResponse{}, err
	}
	credential3, _, err := protobuf.OptionalData(notify, 3)
	if err != nil {
		return PollResponse{}, err
	}
	credential4, _, err := protobuf.OptionalData(notify, 4)
	if err != nil {
		return PollResponse{}, err
	}
	if status == 2 && !lan {
		if len(credential3) == 0 || len(credential3) > 65536 || len(credential4) == 0 || len(credential4) > 65536 {
			return PollResponse{}, errors.New("approved login lacks credentials")
		}
	}
	return PollResponse{
		HasStatus:    true,
		Status:       uint32(status),
		Credential3:  append([]byte(nil), credential3...),
		Credential4:  append([]byte(nil), credential4...),
		LANChallenge: lan,
	}, nil
}

// PushResponse is a decoded CGI 654 saved-device login response.
type PushResponse struct {
	Identifier []byte
	NotifyKey  []byte
}

// PushLogin builds CGI 654 pushloginurl for a saved device.
func PushLogin(profile *DeviceProfile, username string, token, publicKey []byte) ([]byte, error) {
	if len(token) == 0 || len(token) > 1024*1024 || len(publicKey) == 0 || len(publicKey) > 1024*1024 {
		return nil, errors.New("invalid saved-device credentials")
	}
	base, err := BaseRequest(profile, 0, 0)
	if err != nil {
		return nil, err
	}
	name, err := text(username, 128, false)
	if err != nil {
		return nil, err
	}
	random32, err := nativecrypto.RandomBytes(32)
	if err != nil {
		return nil, err
	}
	random16, err := nativecrypto.RandomBytes(16)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, name),
		protobuf.Bytes(4, random32),
		protobuf.Bytes(5, protobuf.Buffer(random16)),
		protobuf.Uint(6, 3),
		protobuf.Bytes(8, protobuf.Buffer(token)),
		protobuf.Bytes(10, protobuf.Buffer(publicKey)),
		protobuf.Uint(12, 1),
		protobuf.Bytes(13, []byte("en")),
		protobuf.Uint(14, 0),
		protobuf.Uint(15, 0),
	)
}

// DecodePush parses and validates a CGI 654 response.
func DecodePush(input []byte) (PushResponse, error) {
	fields, err := protobuf.Decode(input)
	if err != nil {
		return PushResponse{}, err
	}
	code, err := protobuf.BaseCode(fields)
	if err != nil {
		return PushResponse{}, err
	}
	if err := checkCode("saved_device_login", code); err != nil {
		return PushResponse{}, err
	}
	identifier, err := protobuf.Data(fields, 2)
	if err != nil {
		return PushResponse{}, err
	}
	keySection, err := protobuf.Data(fields, 3)
	if err != nil {
		return PushResponse{}, err
	}
	notifyKey, err := protobuf.Unbuffer(keySection)
	if err != nil {
		return PushResponse{}, err
	}
	if len(identifier) != 20 || len(notifyKey) != 16 {
		return PushResponse{}, errors.New("unsupported saved-device login state")
	}
	return PushResponse{
		Identifier: append([]byte(nil), identifier...),
		NotifyKey:  append([]byte(nil), notifyKey...),
	}, nil
}

// AutoAuthRequest builds CGI 763 secautoauth for saved credentials.
func AutoAuthRequest(profile *DeviceProfile, uin uint32, autoAuthKey, keyInfo []byte, computerName string, point []byte) ([]byte, error) {
	if len(point) != 57 || point[0] != 4 {
		return nil, errors.New("invalid P224 point")
	}
	token, err := protobuf.Decode(autoAuthKey)
	if err != nil {
		return nil, err
	}
	part1Section, err := protobuf.Data(token, 1)
	if err != nil {
		return nil, err
	}
	part1, err := protobuf.Unbuffer(part1Section)
	if err != nil {
		return nil, err
	}
	part2Section, err := protobuf.Data(token, 2)
	if err != nil {
		return nil, err
	}
	part2, err := protobuf.Unbuffer(part2Section)
	if err != nil {
		return nil, err
	}
	if len(part1) != 32 || len(part2) == 0 {
		return nil, errors.New("unsupported saved auto-auth token")
	}
	wt, err := protobuf.Message(protobuf.Bytes(4, protobuf.Buffer([]byte{0})))
	if err != nil {
		return nil, err
	}
	baseParts := [][]byte{protobuf.Bytes(2, wt)}
	if len(keyInfo) != 0 {
		baseParts = append(baseParts, protobuf.Bytes(5, protobuf.Buffer(keyInfo)))
	}
	baseAuth, err := protobuf.Message(baseParts...)
	if err != nil {
		return nil, err
	}
	base, err := BaseRequest(profile, uin, 12)
	if err != nil {
		return nil, err
	}
	name, err := text(computerName, 255, true)
	if err != nil {
		return nil, err
	}
	deviceType, err := text(profile.DeviceType, 1024, false)
	if err != nil {
		return nil, err
	}
	aes, err := protobuf.Message(
		protobuf.Bytes(1, base),
		protobuf.Bytes(2, baseAuth),
		protobuf.Bytes(3, protobuf.Buffer(autoAuthKey)),
		protobuf.Uint(6, 0),
		protobuf.Bytes(9, name),
		protobuf.Bytes(10, deviceType),
		protobuf.Bytes(11, []byte("en")),
		protobuf.Bytes(12, []byte{}),
		protobuf.Bytes(19, deviceType),
	)
	if err != nil {
		return nil, err
	}
	ecdh, err := protobuf.Message(
		protobuf.Int32(1, 713),
		protobuf.Bytes(2, protobuf.Buffer(point)),
	)
	if err != nil {
		return nil, err
	}
	rsa, err := protobuf.Message(
		protobuf.Bytes(2, protobuf.Buffer(part1)),
		protobuf.Bytes(3, ecdh),
	)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, rsa),
		protobuf.Bytes(2, aes),
	)
}

// ManualAuth builds CGI 252 secmanualauth.
func ManualAuth(profile *DeviceProfile, computerName string, c3, c4, point, keyInfo []byte) ([]byte, error) {
	if len(c3) == 0 || len(c4) == 0 || len(c3) > 65536 || len(c4) > 65536 ||
		len(point) != 57 || point[0] != 4 || len(keyInfo) > 1024*1024 {
		return nil, errors.New("invalid manual auth inputs")
	}
	random16, err := nativecrypto.RandomBytes(16)
	if err != nil {
		return nil, err
	}
	ecdh, err := protobuf.Message(
		protobuf.Int32(1, 713),
		protobuf.Bytes(2, protobuf.Buffer(point)),
	)
	if err != nil {
		return nil, err
	}
	rsa, err := protobuf.Message(
		protobuf.Bytes(1, protobuf.Buffer(random16)),
		protobuf.Bytes(2, ecdh),
		protobuf.Bytes(3, c3),
		protobuf.Bytes(4, c4),
		protobuf.Bytes(5, []byte{}),
	)
	if err != nil {
		return nil, err
	}
	wt, err := protobuf.Message(
		protobuf.Bytes(1, []byte{}),
		protobuf.Bytes(4, protobuf.Buffer([]byte{0})),
	)
	if err != nil {
		return nil, err
	}
	baseParts := [][]byte{protobuf.Bytes(2, wt)}
	if len(keyInfo) != 0 {
		baseParts = append(baseParts, protobuf.Bytes(5, protobuf.Buffer(keyInfo)))
	}
	base, err := protobuf.Message(baseParts...)
	if err != nil {
		return nil, err
	}
	baseRequest, err := BaseRequest(profile, 0, 1)
	if err != nil {
		return nil, err
	}
	name, err := text(computerName, 255, false)
	if err != nil {
		return nil, err
	}
	deviceType, err := text(profile.DeviceType, 1024, false)
	if err != nil {
		return nil, err
	}
	aes, err := protobuf.Message(
		protobuf.Bytes(1, baseRequest),
		protobuf.Bytes(2, base),
		protobuf.Uint(5, 0),
		protobuf.Bytes(8, name),
		protobuf.Bytes(9, deviceType),
		protobuf.Bytes(11, []byte{}),
		protobuf.Int32(13, 1000),
		protobuf.Bytes(19, []byte("0")),
		protobuf.Uint(22, 2),
	)
	if err != nil {
		return nil, err
	}
	return protobuf.Message(
		protobuf.Bytes(1, rsa),
		protobuf.Bytes(2, aes),
	)
}

// DecodeRedirect extracts the long and short host mapping from a -301 auth response.
func DecodeRedirect(fields []protobuf.Field) (longHost, shortHost string, err error) {
	networkRaw, err := protobuf.Data(fields, 5)
	if err != nil {
		return "", "", err
	}
	network, err := protobuf.Decode(networkRaw)
	if err != nil {
		return "", "", err
	}
	hostsRaw, err := protobuf.Data(network, 1)
	if err != nil {
		return "", "", err
	}
	hosts, err := protobuf.Decode(hostsRaw)
	if err != nil {
		return "", "", err
	}
	target := func(source []byte) (string, error) {
		var out string
		for _, field := range hosts {
			if field.Number != 2 || field.Value.Type != protobuf.BytesValue {
				continue
			}
			item, err := protobuf.Decode(field.Value.Bytes)
			if err != nil {
				return "", err
			}
			rawSource, err := protobuf.Data(item, 1)
			if err != nil {
				return "", err
			}
			if string(rawSource) != string(source) {
				continue
			}
			if out != "" {
				return "", errors.New("ambiguous redirect")
			}
			name, err := protobuf.Data(item, 2)
			if err != nil {
				return "", err
			}
			if err := mmtls.ValidateHost(string(name)); err != nil {
				return "", err
			}
			out = string(name)
		}
		if out == "" {
			return "", errors.New("missing redirect mapping")
		}
		return out, nil
	}
	longHost, err = target([]byte("long.weixin.qq.com"))
	if err != nil {
		return "", "", err
	}
	shortHost, err = target([]byte("short.weixin.qq.com"))
	if err != nil {
		return "", "", err
	}
	return longHost, shortHost, nil
}

// UnixTime returns the current Unix time as the native u32 timestamp.
func UnixTime() uint32 {
	return uint32(time.Now().Unix())
}
