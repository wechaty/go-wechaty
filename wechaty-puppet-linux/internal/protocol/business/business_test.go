package business

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/protobuf"
)

func mustMessage(t *testing.T, parts ...[]byte) []byte {
	t.Helper()
	out, err := protobuf.Message(parts...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func testProfile(t *testing.T) (PublicProfile, *nativecrypto.ECDHKey, *ecdsa.PrivateKey) {
	t.Helper()
	staticKey, err := nativecrypto.GenerateP256()
	if err != nil {
		t.Fatal(err)
	}
	signKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&signKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	return PublicProfile{
		Version:      10014,
		Point:        staticKey.Public(),
		SignaturePEM: pemText,
	}, staticKey, signKey
}

func TestPreloginRoundTripCredential1(t *testing.T) {
	profile, staticKey, signKey := testProfile(t)
	requestPlain := []byte("synthetic login request")
	pre, err := Prepare(requestPlain, profile, nil)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(pre.Request)
	if err != nil {
		t.Fatal(err)
	}
	keyRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		t.Fatal(err)
	}
	key, err := protobuf.Decode(keyRaw)
	if err != nil {
		t.Fatal(err)
	}
	clientPoint, err := protobuf.Data(key, 2)
	if err != nil {
		t.Fatal(err)
	}
	encryptedRandom, err := protobuf.Data(fields, 3)
	if err != nil {
		t.Fatal(err)
	}
	authBlock, err := protobuf.Data(fields, 4)
	if err != nil {
		t.Fatal(err)
	}
	encryptedPayload, err := protobuf.Data(fields, 5)
	if err != nil {
		t.Fatal(err)
	}
	sharedRaw, err := staticKey.Derive(clientPoint)
	if err != nil {
		t.Fatal(err)
	}
	shared := nativecrypto.SHA256(sharedRaw)
	aad := nativecrypto.SHA256(append([]byte("1415"), clientPoint...))
	random32, err := nativecrypto.EnvelopeOpen(encryptedRandom, shared[:24], aad)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := nativecrypto.Expand(nativecrypto.HMAC([]byte("security hdkf expand"), random32), aad, 56)
	if err != nil {
		t.Fatal(err)
	}
	payloadAAD := nativecrypto.SHA256(append(append(append([]byte(nil), "1415"...), clientPoint...), append(encryptedRandom, authBlock...)...))
	plain, err := nativecrypto.EnvelopeOpen(encryptedPayload, derived[:24], payloadAAD)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, requestPlain) {
		t.Fatalf("request plaintext = %q", plain)
	}
	serverEphemeral, err := nativecrypto.GenerateP256()
	if err != nil {
		t.Fatal(err)
	}
	responseSharedRaw, err := serverEphemeral.Derive(clientPoint)
	if err != nil {
		t.Fatal(err)
	}
	responseShared := nativecrypto.SHA256(responseSharedRaw)
	responseAAD := nativecrypto.SHA256(concat(
		derived[24:],
		plain,
		[]byte("415"),
		serverEphemeral.Public(),
		[]byte("1"),
	))
	iv, err := nativecrypto.RandomBytes(12)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := nativecrypto.EnvelopeSeal([]byte("synthetic login reply"), responseShared[:24], responseAAD, iv)
	if err != nil {
		t.Fatal(err)
	}
	data := nativecrypto.SHA256(append(append([]byte(nil), encryptedPayload...), ciphertext...))
	signature, err := ecdsa.SignASN1(rand.Reader, signKey, nativecrypto.SHA256(data))
	if err != nil {
		t.Fatal(err)
	}
	keyMessage := mustMessage(t, protobuf.Uint(1, 415), protobuf.Bytes(2, serverEphemeral.Public()))
	response := mustMessage(t,
		protobuf.Bytes(1, keyMessage),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, ciphertext),
		protobuf.Bytes(4, signature),
	)
	reply, err := pre.DecryptReply(response)
	if err != nil {
		t.Fatal(err)
	}
	if string(reply) != "synthetic login reply" {
		t.Fatalf("reply = %q", reply)
	}
}

func TestPreloginRoundTripCredential2WithAuthKey(t *testing.T) {
	profile, staticKey, _ := testProfile(t)
	authKey := bytes.Repeat([]byte{0x33}, 32)
	pre, err := Prepare([]byte("synthetic login"), profile, authKey)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(pre.Request)
	if err != nil {
		t.Fatal(err)
	}
	keyRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		t.Fatal(err)
	}
	key, err := protobuf.Decode(keyRaw)
	if err != nil {
		t.Fatal(err)
	}
	clientPoint, err := protobuf.Data(key, 2)
	if err != nil {
		t.Fatal(err)
	}
	sharedRaw, err := staticKey.Derive(clientPoint)
	if err != nil {
		t.Fatal(err)
	}
	shared := nativecrypto.SHA256(sharedRaw)
	aad := nativecrypto.SHA256(append([]byte("1415"), clientPoint...))
	encryptedRandom, err := protobuf.Data(fields, 3)
	if err != nil {
		t.Fatal(err)
	}
	random32, err := nativecrypto.EnvelopeOpen(encryptedRandom, shared[:24], aad)
	if err != nil {
		t.Fatal(err)
	}
	authBlock, err := protobuf.Data(fields, 4)
	if err != nil {
		t.Fatal(err)
	}
	authRandom, err := nativecrypto.EnvelopeOpen(authBlock, authKey[:24], aad)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(random32, authRandom) {
		t.Fatal("auth block random mismatch")
	}

	serverEphemeral, err := nativecrypto.GenerateP256()
	if err != nil {
		t.Fatal(err)
	}
	responseSharedRaw, err := serverEphemeral.Derive(clientPoint)
	if err != nil {
		t.Fatal(err)
	}
	responseShared := nativecrypto.SHA256(responseSharedRaw)
	encryptedPayload, err := protobuf.Data(fields, 5)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := nativecrypto.Expand(nativecrypto.HMAC([]byte("security hdkf expand"), random32), aad, 56)
	if err != nil {
		t.Fatal(err)
	}
	responseAAD := nativecrypto.SHA256(concat(
		derived[24:],
		[]byte("synthetic login"),
		[]byte("415"),
		serverEphemeral.Public(),
		[]byte("2"),
	))
	_ = encryptedPayload
	iv, err := nativecrypto.RandomBytes(12)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := nativecrypto.EnvelopeSeal([]byte("credential two reply"), responseShared[:24], responseAAD, iv)
	if err != nil {
		t.Fatal(err)
	}
	keyMessage := mustMessage(t, protobuf.Uint(1, 415), protobuf.Bytes(2, serverEphemeral.Public()))
	response := mustMessage(t,
		protobuf.Bytes(1, keyMessage),
		protobuf.Uint(2, 2),
		protobuf.Bytes(3, ciphertext),
	)
	reply, err := pre.DecryptReply(response)
	if err != nil {
		t.Fatal(err)
	}
	if string(reply) != "credential two reply" {
		t.Fatalf("reply = %q", reply)
	}
}

func TestPreloginPacketAndSplit(t *testing.T) {
	profile, _, _ := testProfile(t)
	pre, err := Prepare([]byte("synthetic qr request"), profile, nil)
	if err != nil {
		t.Fatal(err)
	}
	cookie := []byte{1, 2, 3}
	packet, err := PreloginPacket(pre, 502, 10014, cookie)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := Split(packet)
	if err != nil {
		t.Fatal(err)
	}
	if envelope.ReturnCode != 0 || envelope.CGI != 502 {
		t.Fatalf("envelope = %+v", envelope)
	}
	if envelope.Compression != 2 || envelope.Encryption != 12 {
		t.Fatalf("policy = %+v", envelope)
	}
	if !bytes.Equal(envelope.Cookie, cookie) {
		t.Fatalf("cookie = %x", envelope.Cookie)
	}
	if !bytes.Equal(envelope.Payload, pre.Request) {
		t.Fatal("payload mismatch")
	}
	if envelope.OriginalLength != len("synthetic qr request") || envelope.PreEncryptionLength != len("synthetic qr request") {
		t.Fatalf("lengths = %d/%d", envelope.OriginalLength, envelope.PreEncryptionLength)
	}
}

func TestSplitRejectsMalformed(t *testing.T) {
	for _, input := range [][]byte{
		nil,
		{0xbf, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		{0xbf, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff},
	} {
		if _, err := Split(input); err == nil {
			t.Fatalf("accepted malformed %x", input)
		}
	}
}

func TestAccountKeysWithoutECDH(t *testing.T) {
	rawSession := []byte("synthetic session key")
	requestKey := []byte("request key material")
	responseKey := []byte("response key material")
	auth := mustMessage(t,
		protobuf.Bytes(3, protobuf.Buffer(rawSession)),
		protobuf.Uint(19, 0),
		protobuf.Bytes(23, protobuf.Buffer(requestKey)),
		protobuf.Bytes(24, protobuf.Buffer(responseKey)),
	)
	inner, err := nativecrypto.GenerateP224()
	if err != nil {
		t.Fatal(err)
	}
	session, req, resp, err := AccountKeys(inner, auth)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(session, rawSession) || !bytes.Equal(req, requestKey) || !bytes.Equal(resp, responseKey) {
		t.Fatalf("keys = %x/%x/%x", session, req, resp)
	}
}

func TestAccountKeysWithP224ECDH(t *testing.T) {
	inner, err := nativecrypto.GenerateP224()
	if err != nil {
		t.Fatal(err)
	}
	peer, err := nativecrypto.GenerateP224()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := inner.Derive(peer.Public())
	if err != nil {
		t.Fatal(err)
	}
	rawSession := []byte("synthetic session key")
	encrypted, err := nativecrypto.CBCEncrypt(rawSession, nativecrypto.MD5(secret))
	if err != nil {
		t.Fatal(err)
	}
	auth := mustMessage(t,
		protobuf.Bytes(2, mustMessage(t, protobuf.Uint(1, 713), protobuf.Bytes(2, protobuf.Buffer(peer.Public())))),
		protobuf.Bytes(3, protobuf.Buffer(encrypted)),
		protobuf.Uint(19, 4),
	)
	session, _, _, err := AccountKeys(inner, auth)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(session, rawSession) {
		t.Fatalf("session = %x", session)
	}
}

func TestAccountKeysRejections(t *testing.T) {
	inner, err := nativecrypto.GenerateP224()
	if err != nil {
		t.Fatal(err)
	}
	auth := mustMessage(t,
		protobuf.Bytes(3, protobuf.Buffer([]byte("session"))),
		protobuf.Uint(19, 4),
	)
	if _, _, _, err := AccountKeys(inner, auth); err == nil {
		t.Fatal("missing ECDH section accepted")
	}
	auth = mustMessage(t,
		protobuf.Bytes(3, protobuf.Buffer(nil)),
		protobuf.Uint(19, 0),
	)
	if _, _, _, err := AccountKeys(inner, auth); err == nil {
		t.Fatal("empty session accepted")
	}
}

func TestProfileForRegion(t *testing.T) {
	for _, region := range []uint32{1, 2} {
		profile, err := ProfileForRegion(region)
		if err != nil {
			t.Fatal(err)
		}
		if len(profile.Point) != 65 || profile.Point[0] != 4 || profile.SignaturePEM == "" {
			t.Fatalf("region %d profile = %+v", region, profile)
		}
	}
	if _, err := ProfileForRegion(3); err == nil {
		t.Fatal("region 3 accepted")
	}
}

func TestChecksumVectors(t *testing.T) {
	if got := Checksum(0, nil); got != 0x4e970913 {
		t.Fatalf("checksum = %#x", got)
	}
	if got := Checksum(1, []byte("a")); got != 0x39d20759 {
		t.Fatalf("checksum = %#x", got)
	}
}

func TestDecryptReplyRejectsBadCredentialAndSignature(t *testing.T) {
	profile, _, _ := testProfile(t)
	pre, err := Prepare([]byte("synthetic"), profile, nil)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := protobuf.Decode(pre.Request)
	if err != nil {
		t.Fatal(err)
	}
	keyRaw, err := protobuf.Data(fields, 2)
	if err != nil {
		t.Fatal(err)
	}
	key, err := protobuf.Decode(keyRaw)
	if err != nil {
		t.Fatal(err)
	}
	point, err := protobuf.Data(key, 2)
	if err != nil {
		t.Fatal(err)
	}
	serverEphemeral, err := nativecrypto.GenerateP256()
	if err != nil {
		t.Fatal(err)
	}
	keyMessage := mustMessage(t, protobuf.Uint(1, 415), protobuf.Bytes(2, serverEphemeral.Public()))
	_ = point
	for _, credential := range []uint64{0, 3} {
		response := mustMessage(t,
			protobuf.Bytes(1, keyMessage),
			protobuf.Uint(2, credential),
			protobuf.Bytes(3, []byte("ciphertext")),
		)
		if _, err := pre.DecryptReply(response); err == nil {
			t.Fatalf("credential %d accepted", credential)
		}
	}
	response := mustMessage(t,
		protobuf.Bytes(1, keyMessage),
		protobuf.Uint(2, 1),
		protobuf.Bytes(3, []byte("ciphertext")),
		protobuf.Bytes(4, []byte("not a signature")),
	)
	if _, err := pre.DecryptReply(response); err == nil {
		t.Fatal("bad signature accepted")
	}
}
