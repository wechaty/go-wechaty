package business

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
)

// AuthState is the authentication material needed by an account request.
type AuthState struct {
	ClientVersion int32
	UIN           uint32
	Cookie        []byte
	SessionKey    []byte
	RequestKey    []byte
	ResponseKey   []byte
}

// ServiceRejected is a verified non-zero native service code.
type ServiceRejected struct {
	Service string
	Code    int32
}

func (e *ServiceRejected) Error() string {
	return fmt.Sprintf("native service %s rejected with code %d", e.Service, e.Code)
}

// AuthenticatedPacket is one prepared account request and its reply key.
type AuthenticatedPacket struct {
	Packet []byte
	CGI    uint16
	Mode   uint8
	key    []byte
}

// PrepareAuthenticated encrypts one account request with the native policy.
func PrepareAuthenticated(state AuthState, cgi uint16, plain []byte) (*AuthenticatedPacket, error) {
	if len(plain) > limits.MaxMessageBytes {
		return nil, errors.New("authenticated request too large")
	}
	if len(state.Cookie) > 15 {
		return nil, errors.New("invalid auth cookie")
	}
	mode := uint8(5)
	if len(state.RequestKey) != 0 && len(state.ResponseKey) != 0 {
		mode = 13
	}
	var body []byte
	compressed := false
	if mode == 5 {
		zipped, err := nativecrypto.Deflate(plain)
		if err != nil {
			return nil, err
		}
		if len(zipped) < len(plain) {
			body = zipped
			compressed = true
		} else {
			body = plain
		}
		if len(state.SessionKey) != 16 {
			return nil, errors.New("invalid origin session key")
		}
	} else {
		if len(state.RequestKey) != 24 || len(state.ResponseKey) != 24 {
			return nil, errors.New("invalid main session keys")
		}
		body = plain
	}
	var key []byte
	var encrypted []byte
	var err error
	if mode == 13 {
		key = append([]byte(nil), state.ResponseKey...)
		iv, ivErr := nativecrypto.RandomBytes(12)
		if ivErr != nil {
			return nil, ivErr
		}
		encrypted, err = nativecrypto.EnvelopeSeal(body, state.RequestKey, nil, iv)
	} else {
		key = append([]byte(nil), state.SessionKey...)
		encrypted, err = nativecrypto.CBCEncrypt(body, key)
	}
	if err != nil {
		return nil, err
	}
	notice, err := nativecrypto.NoticeID(encrypted)
	if err != nil {
		return nil, err
	}
	seqBytes, err := nativecrypto.RandomBytes(2)
	if err != nil {
		return nil, err
	}
	compression := uint8(2)
	if compressed {
		compression = 1
	}
	packet, err := Pack(PacketPolicy{
		ClientVersion:       uint32(state.ClientVersion),
		UIN:                 state.UIN,
		Cookie:              state.Cookie,
		CGI:                 cgi,
		OriginalLength:      len(plain),
		PreEncryptionLength: len(body),
		KeyVersion:          0,
		CertVersion:         39,
		Checksum:            Checksum(state.UIN, plain),
		Compression:         compression,
		Encryption:          mode,
		NoticeID:            notice,
		Sequence:            binary.BigEndian.Uint16(seqBytes),
	}, encrypted)
	if err != nil {
		nativecrypto.Zero(key)
		return nil, err
	}
	return &AuthenticatedPacket{Packet: packet, CGI: cgi, Mode: mode, key: key}, nil
}

// DecodeVerifiedTransportReply parses one authenticated response. Call it only
// on the plaintext returned by the authenticated MMTLS transport.
func (p *AuthenticatedPacket) DecodeVerifiedTransportReply(input []byte) ([]byte, []byte, error) {
	envelope, err := Split(input)
	if err != nil {
		return nil, nil, err
	}
	if envelope.ReturnCode != 0 {
		return nil, nil, &ServiceRejected{Service: "native_envelope", Code: envelope.ReturnCode}
	}
	if envelope.CGI != uint64(p.CGI) || envelope.Encryption != p.Mode || (envelope.Compression != 1 && envelope.Compression != 2) {
		return nil, nil, errors.New("unsupported authenticated response policy")
	}
	var body []byte
	if p.Mode == 13 {
		body, err = nativecrypto.EnvelopeOpen(envelope.Payload, p.key, nil)
	} else {
		body, err = nativecrypto.CBCDecrypt(envelope.Payload, p.key)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(body) != envelope.PreEncryptionLength {
		return nil, nil, errors.New("authenticated body length mismatch")
	}
	plain := body
	if envelope.Compression == 1 {
		plain, err = nativecrypto.Inflate(body)
		if err != nil {
			return nil, nil, err
		}
	}
	if len(plain) != envelope.OriginalLength {
		return nil, nil, errors.New("authenticated plaintext length mismatch")
	}
	return plain, envelope.Cookie, nil
}

// Zero overwrites the stored reply key.
func (p *AuthenticatedPacket) Zero() {
	if p == nil {
		return
	}
	nativecrypto.Zero(p.key)
	nativecrypto.Zero(p.Packet)
}
