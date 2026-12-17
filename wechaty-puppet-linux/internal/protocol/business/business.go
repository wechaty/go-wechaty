// Package business implements the native business envelope and pre-login
// exchange that sits above MMTLS.
package business

import (
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

// PublicProfile is a pinned business certificate profile.
type PublicProfile struct {
	Version      uint16
	Point        []byte
	SignaturePEM string
}

type pinsFile struct {
	Profiles []struct {
		CertVersion  uint16 `json:"certVersion"`
		ECDHPointHex string `json:"ecdhPointHex"`
		ECDSAPEM     string `json:"ecdsaPEM"`
	} `json:"profiles"`
}

//go:embed pins.json
var pinsJSON []byte

// ProfileForRegion returns the pinned business profile for a certificate
// region (1 or 2).
func ProfileForRegion(region uint32) (PublicProfile, error) {
	var version uint16
	switch region {
	case 1:
		version = 10014
	case 2:
		version = 50005
	default:
		return PublicProfile{}, errors.New("unsupported business certificate region")
	}
	var f pinsFile
	if err := json.Unmarshal(pinsJSON, &f); err != nil {
		return PublicProfile{}, err
	}
	for _, p := range f.Profiles {
		if p.CertVersion != version {
			continue
		}
		point, err := hex.DecodeString(p.ECDHPointHex)
		if err != nil {
			return PublicProfile{}, err
		}
		return PublicProfile{Version: version, Point: point, SignaturePEM: p.ECDSAPEM}, nil
	}
	return PublicProfile{}, errors.New("missing business pin")
}

// Prelogin holds one prepared pre-login request and its secrets.
type Prelogin struct {
	Request          []byte
	plain            []byte
	local            *nativecrypto.ECDHKey
	derived          []byte
	encryptedPayload []byte
	signaturePEM     string
	hasAuthKey       bool
}

// Prepare builds a pre-login request for plain using the pinned profile.
func Prepare(plain []byte, profile PublicProfile, authKey []byte) (*Prelogin, error) {
	if len(plain) > limits.MaxMessageBytes {
		return nil, errors.New("prelogin plaintext too large")
	}
	if len(profile.Point) != 65 || profile.Point[0] != 4 {
		return nil, errors.New("invalid business pin")
	}
	if len(authKey) != 0 && len(authKey) < 24 {
		return nil, errors.New("invalid saved Hybrid auth key")
	}
	local, err := nativecrypto.GenerateP256()
	if err != nil {
		return nil, err
	}
	point := local.Public()
	prefix := append([]byte("1415"), point...)
	aad := nativecrypto.SHA256(prefix)
	sharedRaw, err := local.Derive(profile.Point)
	if err != nil {
		return nil, err
	}
	shared := nativecrypto.SHA256(sharedRaw)
	nativecrypto.Zero(sharedRaw)
	random32, err := nativecrypto.RandomBytes(32)
	if err != nil {
		return nil, err
	}
	iv, err := nativecrypto.RandomBytes(12)
	if err != nil {
		return nil, err
	}
	encryptedRandom, err := nativecrypto.EnvelopeSeal(random32, shared[:24], aad, iv)
	if err != nil {
		return nil, err
	}
	var authBlock []byte
	if len(authKey) != 0 {
		iv, err := nativecrypto.RandomBytes(12)
		if err != nil {
			return nil, err
		}
		authBlock, err = nativecrypto.EnvelopeSeal(random32, authKey[:24], aad, iv)
		if err != nil {
			return nil, err
		}
	}
	extracted := nativecrypto.HMAC([]byte("security hdkf expand"), random32)
	derived, err := nativecrypto.Expand(extracted, aad, 56)
	if err != nil {
		return nil, err
	}
	payloadAAD := nativecrypto.SHA256(append(append(append([]byte(nil), prefix...), encryptedRandom...), authBlock...))
	iv, err = nativecrypto.RandomBytes(12)
	if err != nil {
		return nil, err
	}
	encryptedPayload, err := nativecrypto.EnvelopeSeal(plain, derived[:24], payloadAAD, iv)
	nativecrypto.Zero(random32)
	nativecrypto.Zero(extracted)
	if err != nil {
		return nil, err
	}
	keyMessage, err := protobuf.Message(
		protobuf.Uint(1, 415),
		protobuf.Bytes(2, point),
	)
	if err != nil {
		return nil, err
	}
	request, err := protobuf.Message(
		protobuf.Uint(1, 1),
		protobuf.Bytes(2, keyMessage),
		protobuf.Bytes(3, encryptedRandom),
		protobuf.Bytes(4, authBlock),
		protobuf.Bytes(5, encryptedPayload),
	)
	if err != nil {
		return nil, err
	}
	return &Prelogin{
		Request:          request,
		plain:            append([]byte(nil), plain...),
		local:            local,
		derived:          derived,
		encryptedPayload: encryptedPayload,
		signaturePEM:     profile.SignaturePEM,
		hasAuthKey:       len(authKey) != 0,
	}, nil
}

// Zero overwrites the prepared request's secret fields.
func (p *Prelogin) Zero() {
	if p == nil {
		return
	}
	nativecrypto.Zero(p.plain)
	nativecrypto.Zero(p.derived)
	nativecrypto.Zero(p.encryptedPayload)
	if p.local != nil {
		p.local.Zero()
		p.local = nil
	}
}

// DecryptReply authenticates and decrypts one business pre-login reply.
func (p *Prelogin) DecryptReply(reply []byte) ([]byte, error) {
	fields, err := protobuf.Decode(reply)
	if err != nil {
		return nil, err
	}
	keyRaw, err := protobuf.Data(fields, 1)
	if err != nil {
		return nil, err
	}
	key, err := protobuf.Decode(keyRaw)
	if err != nil {
		return nil, err
	}
	if curve, err := protobuf.Scalar(key, 1); err != nil || curve != 415 {
		return nil, errors.New("unsupported business curve")
	}
	point, err := protobuf.Data(key, 2)
	if err != nil {
		return nil, err
	}
	credential, err := protobuf.Scalar(fields, 2)
	if err != nil {
		return nil, err
	}
	if len(point) != 65 || point[0] != 4 || (credential != 1 && credential != 2) || (credential == 2 && !p.hasAuthKey) {
		return nil, errors.New("unsupported business credential")
	}
	ciphertext, err := protobuf.Data(fields, 3)
	if err != nil {
		return nil, err
	}
	if credential == 1 {
		signature, err := protobuf.Data(fields, 4)
		if err != nil {
			return nil, err
		}
		data := nativecrypto.SHA256(append(append([]byte(nil), p.encryptedPayload...), ciphertext...))
		if err := nativecrypto.VerifyP256Signature(p.signaturePEM, data, signature); err != nil {
			return nil, err
		}
	}
	sharedRaw, err := p.local.Derive(point)
	if err != nil {
		return nil, err
	}
	shared := nativecrypto.SHA256(sharedRaw)
	aad := nativecrypto.SHA256(concat(
		p.derived[24:],
		p.plain,
		[]byte("415"),
		point,
		[]byte(fmt.Sprintf("%d", credential)),
	))
	plain, err := nativecrypto.EnvelopeOpen(ciphertext, shared[:24], aad)
	nativecrypto.Zero(shared)
	return plain, err
}

// PacketPolicy is the native business packet header policy.
type PacketPolicy struct {
	ClientVersion       uint32
	UIN                 uint32
	Cookie              []byte
	CGI                 uint16
	OriginalLength      int
	PreEncryptionLength int
	KeyVersion          uint16
	CertVersion         uint16
	Checksum            uint32
	Compression         uint8
	Encryption          uint8
	NoticeID            uint32
	Sequence            uint16
}

// Pack builds one native business packet.
func Pack(policy PacketPolicy, encrypted []byte) ([]byte, error) {
	if len(policy.Cookie) > 15 || policy.Compression > 3 || policy.Encryption > 15 {
		return nil, errors.New("invalid business policy")
	}
	if policy.OriginalLength > limits.MaxMessageBytes || policy.PreEncryptionLength > limits.MaxMessageBytes {
		return nil, errors.New("business payload too large")
	}
	tail := make([]byte, 0, 64)
	var u32 [4]byte
	binary.BigEndian.PutUint32(u32[:], policy.ClientVersion)
	tail = append(tail, u32[:]...)
	binary.BigEndian.PutUint32(u32[:], policy.UIN)
	tail = append(tail, u32[:]...)
	tail = append(tail, policy.Cookie...)
	tail = append(tail, protobuf.Varint(uint64(policy.CGI))...)
	tail = append(tail, protobuf.Varint(uint64(policy.OriginalLength))...)
	tail = append(tail, protobuf.Varint(uint64(policy.PreEncryptionLength))...)
	tail = append(tail, protobuf.Varint(uint64(policy.KeyVersion))...)
	tail = append(tail, protobuf.Varint(uint64(policy.CertVersion))...)
	tail = append(tail, protobuf.Varint(uint64(policy.Checksum))...)
	tail = append(tail, 0xff)
	tail = append(tail, protobuf.Varint(uint64(policy.NoticeID))...)
	tail = append(tail, 0, 0)
	tail = append(tail, protobuf.Varint(0)...)
	var seq [2]byte
	binary.BigEndian.PutUint16(seq[:], policy.Sequence)
	tail = append(tail, seq[:]...)
	length := len(tail) + 3
	if length > 63 {
		return nil, errors.New("unsupported extended business header")
	}
	flags := uint16(length)<<2 | uint16(policy.Compression) | uint16(len(policy.Cookie))<<8 | uint16(policy.Encryption)<<12
	out := make([]byte, 0, 3+len(tail)+len(encrypted))
	out = append(out, 0xbf)
	var flagsLE [2]byte
	binary.LittleEndian.PutUint16(flagsLE[:], flags)
	out = append(out, flagsLE[:]...)
	out = append(out, tail...)
	out = append(out, encrypted...)
	return out, nil
}

// PreloginPacket wraps a pre-login request for its CGI.
func PreloginPacket(prelogin *Prelogin, cgi, keyVersion uint16, cookie []byte) ([]byte, error) {
	noticeID, err := nativecrypto.NoticeID(prelogin.Request)
	if err != nil {
		return nil, err
	}
	seqBytes, err := nativecrypto.RandomBytes(2)
	if err != nil {
		return nil, err
	}
	sequence := binary.BigEndian.Uint16(seqBytes)
	return Pack(PacketPolicy{
		ClientVersion:       0,
		UIN:                 0,
		Cookie:              cookie,
		CGI:                 cgi,
		OriginalLength:      len(prelogin.plain),
		PreEncryptionLength: len(prelogin.plain),
		KeyVersion:          keyVersion,
		CertVersion:         0,
		Checksum:            0,
		Compression:         2,
		Encryption:          12,
		NoticeID:            noticeID,
		Sequence:            sequence,
	}, prelogin.Request)
}

// Envelope is a parsed business packet.
type Envelope struct {
	ReturnCode          int32
	CGI                 uint64
	OriginalLength      int
	PreEncryptionLength int
	Compression         uint8
	Encryption          uint8
	Cookie              []byte
	Payload             []byte
}

// Split parses a business packet.
func Split(input []byte) (Envelope, error) {
	if len(input) < 10 {
		return Envelope{}, errors.New("truncated business response")
	}
	base := 0
	if input[0] == 0xbf {
		base = 1
	}
	if len(input) < base+10 {
		return Envelope{}, errors.New("truncated business response")
	}
	flags := binary.LittleEndian.Uint16(input[base : base+2])
	header := int((flags >> 2) & 63)
	cookieLen := int((flags >> 8) & 15)
	cookieOffset := base + 10
	if header < cookieOffset+cookieLen || header > len(input) {
		return Envelope{}, errors.New("invalid business boundary")
	}
	returnCode := int32(binary.BigEndian.Uint32(input[base+2 : base+6]))
	offset := cookieOffset + cookieLen
	cgi, err := protobuf.ReadVarint(input[:header], &offset)
	if err != nil {
		return Envelope{}, err
	}
	originalLength, err := protobuf.ReadVarint(input[:header], &offset)
	if err != nil {
		return Envelope{}, err
	}
	preEncryptionLength, err := protobuf.ReadVarint(input[:header], &offset)
	if err != nil {
		return Envelope{}, err
	}
	if _, err := protobuf.ReadVarint(input[:header], &offset); err != nil {
		return Envelope{}, err
	}
	if _, err := protobuf.ReadVarint(input[:header], &offset); err != nil {
		return Envelope{}, err
	}
	if base == 0 && offset != header {
		return Envelope{}, errors.New("unknown business response extension")
	}
	if originalLength > limits.MaxMessageBytes || preEncryptionLength > limits.MaxMessageBytes {
		return Envelope{}, errors.New("response too large")
	}
	cookie := append([]byte(nil), input[cookieOffset:cookieOffset+cookieLen]...)
	return Envelope{
		ReturnCode:          returnCode,
		CGI:                 cgi,
		OriginalLength:      int(originalLength),
		PreEncryptionLength: int(preEncryptionLength),
		Compression:         uint8(flags & 3),
		Encryption:          uint8(flags >> 12),
		Cookie:              cookie,
		Payload:             append([]byte(nil), input[header:]...),
	}, nil
}

// Checksum mirrors the native business checksum.
func Checksum(uin uint32, payload []byte) uint32 {
	return nativecrypto.Checksum(uin, payload)
}

// AccountKeys extracts the session and optional request/response keys from an
// auth section.
func AccountKeys(inner *nativecrypto.ECDHKey, auth []byte) (session, requestKey, responseKey []byte, err error) {
	fields, err := protobuf.Decode(auth)
	if err != nil {
		return nil, nil, nil, err
	}
	flags := uint64(0)
	if v, err := protobuf.Optional(fields, 19); err != nil {
		return nil, nil, nil, err
	} else if v != nil {
		if v.Type != protobuf.VarintValue {
			return nil, nil, nil, errors.New("invalid auth flags")
		}
		flags = v.Varint
	}
	rawSection, err := protobuf.Data(fields, 3)
	if err != nil {
		return nil, nil, nil, err
	}
	raw, err := protobuf.Unbuffer(rawSection)
	if err != nil {
		return nil, nil, nil, err
	}
	if flags&4 != 0 {
		ecdhRaw, err := protobuf.Data(fields, 2)
		if err != nil {
			return nil, nil, nil, err
		}
		e, err := protobuf.Decode(ecdhRaw)
		if err != nil {
			return nil, nil, nil, err
		}
		if curve, err := protobuf.Scalar(e, 1); err != nil || curve != 713 {
			return nil, nil, nil, errors.New("unsupported account curve")
		}
		pointSection, err := protobuf.Data(e, 2)
		if err != nil {
			return nil, nil, nil, err
		}
		point, err := protobuf.Unbuffer(pointSection)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(point) != 57 || point[0] != 4 {
			return nil, nil, nil, errors.New("invalid account point")
		}
		secret, err := inner.Derive(point)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(secret) != 28 {
			return nil, nil, nil, errors.New("invalid P-224 secret")
		}
		key := nativecrypto.MD5(secret)
		session, err = nativecrypto.CBCDecrypt(raw, key)
		nativecrypto.Zero(key)
		nativecrypto.Zero(secret)
		if err != nil {
			return nil, nil, nil, err
		}
	} else {
		session = raw
	}
	if len(session) == 0 || len(session) > 65536 {
		return nil, nil, nil, errors.New("invalid derived session key")
	}
	get := func(n uint32) ([]byte, error) {
		raw, ok, err := protobuf.OptionalData(fields, n)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		return protobuf.Unbuffer(raw)
	}
	requestKey, err = get(23)
	if err != nil {
		return nil, nil, nil, err
	}
	responseKey, err = get(24)
	if err != nil {
		return nil, nil, nil, err
	}
	return session, requestKey, responseKey, nil
}

func concat(parts ...[]byte) []byte {
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	out := make([]byte, 0, size)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
