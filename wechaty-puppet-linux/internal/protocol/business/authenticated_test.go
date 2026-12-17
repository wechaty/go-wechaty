package business

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
)

func testAuthState(mode13 bool) AuthState {
	state := AuthState{
		ClientVersion: -227271398,
		UIN:           12345,
		Cookie:        []byte{1, 2, 3},
		SessionKey:    bytes.Repeat([]byte{0x11}, 16),
	}
	if mode13 {
		state.RequestKey = bytes.Repeat([]byte{0x22}, 24)
		state.ResponseKey = bytes.Repeat([]byte{0x33}, 24)
	}
	return state
}

func replyPacket(t *testing.T, state AuthState, cgi uint16, mode uint8, reply []byte, returnCode int32, cookie []byte) []byte {
	t.Helper()
	body := reply
	compression := uint8(2)
	var encrypted []byte
	var err error
	if mode == 5 {
		zipped, zipErr := nativecrypto.Deflate(reply)
		if zipErr != nil {
			t.Fatal(zipErr)
		}
		if len(zipped) < len(reply) {
			body = zipped
			compression = 1
		}
		encrypted, err = nativecrypto.CBCEncrypt(body, state.SessionKey)
	} else {
		iv, ivErr := nativecrypto.RandomBytes(12)
		if ivErr != nil {
			t.Fatal(ivErr)
		}
		encrypted, err = nativecrypto.EnvelopeSeal(body, state.ResponseKey, nil, iv)
	}
	if err != nil {
		t.Fatal(err)
	}
	notice, err := nativecrypto.NoticeID(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	packet, err := Pack(PacketPolicy{
		ClientVersion:       0,
		UIN:                 state.UIN,
		Cookie:              cookie,
		CGI:                 cgi,
		OriginalLength:      len(reply),
		PreEncryptionLength: len(body),
		KeyVersion:          0,
		CertVersion:         39,
		Checksum:            Checksum(state.UIN, reply),
		Compression:         compression,
		Encryption:          mode,
		NoticeID:            notice,
		Sequence:            binary.BigEndian.Uint16([]byte{0, 7}),
	}, encrypted)
	if err != nil {
		t.Fatal(err)
	}
	if returnCode != 0 {
		base := binary.BigEndian.Uint32(packet[3:7])
		_ = base
		// Rebuild the packet with a non-zero return code in its fixed header.
		binary.BigEndian.PutUint32(packet[3:7], uint32(returnCode))
	}
	return packet
}

func TestAuthenticatedPacketMode13RoundTrip(t *testing.T) {
	state := testAuthState(true)
	packet, err := PrepareAuthenticated(state, 522, []byte("synthetic send"))
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Zero()
	if packet.Mode != 13 {
		t.Fatalf("mode = %d", packet.Mode)
	}
	envelope, err := Split(packet.Packet)
	if err != nil {
		t.Fatal(err)
	}
	if envelope.CGI != 522 || envelope.Encryption != 13 || envelope.Compression != 2 {
		t.Fatalf("envelope = %+v", envelope)
	}
	if !bytes.Equal(envelope.Cookie, state.Cookie) {
		t.Fatalf("cookie = %x", envelope.Cookie)
	}
	reply := []byte("synthetic accepted reply")
	cookie := []byte{9, 9}
	plain, nextCookie, err := packet.DecodeVerifiedTransportReply(replyPacket(t, state, 522, 13, reply, 0, cookie))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, reply) || !bytes.Equal(nextCookie, cookie) {
		t.Fatalf("plain/cookie = %q/%x", plain, nextCookie)
	}
}

func TestAuthenticatedPacketMode5RoundTrip(t *testing.T) {
	state := testAuthState(false)
	plainRequest := bytes.Repeat([]byte("synthetic send "), 100)
	packet, err := PrepareAuthenticated(state, 138, plainRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Zero()
	if packet.Mode != 5 {
		t.Fatalf("mode = %d", packet.Mode)
	}
	envelope, err := Split(packet.Packet)
	if err != nil {
		t.Fatal(err)
	}
	if envelope.CGI != 138 || envelope.Encryption != 5 {
		t.Fatalf("envelope = %+v", envelope)
	}
	if envelope.Compression != 1 && envelope.Compression != 2 {
		t.Fatalf("compression = %d", envelope.Compression)
	}
	reply := bytes.Repeat([]byte("synthetic sync reply "), 50)
	plain, _, err := packet.DecodeVerifiedTransportReply(replyPacket(t, state, 138, 5, reply, 0, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, reply) {
		t.Fatal("reply mismatch")
	}
}

func TestAuthenticatedPacketRejections(t *testing.T) {
	state := testAuthState(true)
	packet, err := PrepareAuthenticated(state, 522, []byte("synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Zero()
	valid := replyPacket(t, state, 522, 13, []byte("reply"), 0, nil)

	wrongCGI, _ := Pack(PacketPolicy{
		ClientVersion: 0, UIN: state.UIN, CGI: 523, OriginalLength: 0, PreEncryptionLength: 0,
		Compression: 2, Encryption: 13, CertVersion: 39,
	}, nil)
	if _, _, err := packet.DecodeVerifiedTransportReply(wrongCGI); err == nil {
		t.Fatal("wrong CGI accepted")
	}
	if _, _, err := packet.DecodeVerifiedTransportReply(replyPacket(t, state, 522, 13, []byte("reply"), 7, nil)); err == nil {
		t.Fatal("service rejection accepted")
	} else {
		var rejected *ServiceRejected
		if !errors.As(err, &rejected) || rejected.Code != 7 {
			t.Fatalf("rejection error = %v", err)
		}
	}
	tampered := append([]byte(nil), valid...)
	tampered[len(tampered)-1] ^= 1
	if _, _, err := packet.DecodeVerifiedTransportReply(tampered); err == nil {
		t.Fatal("tampered reply accepted")
	}
}

func TestAuthenticatedPacketValidation(t *testing.T) {
	if _, err := PrepareAuthenticated(AuthState{Cookie: make([]byte, 16)}, 1, []byte("x")); err == nil {
		t.Fatal("oversized cookie accepted")
	}
	if _, err := PrepareAuthenticated(AuthState{}, 1, []byte("x")); err == nil {
		t.Fatal("missing session key accepted")
	}
	var packet AuthenticatedPacket
	packet.Zero()
	if packet.key != nil {
		t.Fatal("zero of nil packet failed")
	}
}
