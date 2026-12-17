package nativecrypto

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}
	return b
}

func TestExpandRFC5869(t *testing.T) {
	prk := mustHex(t, "077709362c2e32df0ddc3f0dc47bba6390b6c73bb50f9c3122ec844ad7c2b3e5")
	info := mustHex(t, "f0f1f2f3f4f5f6f7f8f9")
	got, err := Expand(prk, info, 42)
	if err != nil {
		t.Fatal(err)
	}
	want := mustHex(t, "3cb25f25faacd57a90434f64d0362f2a2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865")
	if !bytes.Equal(got, want) {
		t.Fatalf("expand = %x, want %x", got, want)
	}
	if _, err := Expand(prk, info, 0); err == nil {
		t.Fatal("zero-size expand accepted")
	}
}

func TestEnvelopeKnownAnswerDecrypts(t *testing.T) {
	key := make([]byte, 24)
	for i := range key {
		key[i] = byte(i)
	}
	fixture := mustHex(t, "9e65093555920046fdfa90d437e2f0b922d46623768c7870b390381087bb0d11fa5af671c9b301db000102030405060708090a0b0d4ecbc764b639df9549f03800165ea6")
	got, err := EnvelopeOpen(fixture, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "synthetic native session request" {
		t.Fatalf("plaintext = %q", got)
	}
}

func TestEnvelopeRoundTripAndTamper(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 24)
	iv := bytes.Repeat([]byte{8}, 12)
	aad := SHA256([]byte("envelope aad"))
	sealed, err := EnvelopeSeal([]byte("synthetic payload"), key, aad, iv)
	if err != nil {
		t.Fatal(err)
	}
	got, err := EnvelopeOpen(sealed, key, aad)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "synthetic payload" {
		t.Fatalf("plaintext = %q", got)
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := EnvelopeOpen(sealed, key, aad); err == nil {
		t.Fatal("tampered envelope accepted")
	}
}

func TestECDSASharedSecretVector(t *testing.T) {
	own, err := fromPrivate(elliptic.P256(), []byte{1})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := fromPrivate(elliptic.P256(), []byte{1, 123})
	if err != nil {
		t.Fatal(err)
	}
	shared, err := own.Derive(peer.Public())
	if err != nil {
		t.Fatal(err)
	}
	want := mustHex(t, "005543894af3d00ed7d740abdbd75c96b06877b787db5f70eea78b90a8d7c00a")
	if !bytes.Equal(shared, want) {
		t.Fatalf("shared = %x, want %x", shared, want)
	}
	reverse, err := peer.Derive(own.Public())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(shared, reverse) {
		t.Fatal("shared secrets differ")
	}
}

func TestP224SharedSecretWidth(t *testing.T) {
	a, err := fromPrivate(elliptic.P224(), []byte{1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := fromPrivate(elliptic.P224(), []byte{2})
	if err != nil {
		t.Fatal(err)
	}
	shared, err := a.Derive(b.Public())
	if err != nil {
		t.Fatal(err)
	}
	if len(shared) != 28 {
		t.Fatalf("P-224 shared width = %d, want 28", len(shared))
	}
	reverse, err := b.Derive(a.Public())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(shared, reverse) {
		t.Fatal("P-224 shared secrets differ")
	}
	if _, err := a.Derive([]byte{4, 1, 2}); err == nil {
		t.Fatal("invalid peer point accepted")
	}
}

func TestCBCRoundTripAndPadding(t *testing.T) {
	key := []byte("short-key")
	for _, size := range []int{0, 1, 15, 16, 17, 100} {
		plain := bytes.Repeat([]byte{0xa5}, size)
		sealed, err := CBCEncrypt(plain, key)
		if err != nil {
			t.Fatal(err)
		}
		if len(sealed)%16 != 0 || len(sealed) == 0 {
			t.Fatalf("ciphertext length = %d", len(sealed))
		}
		got, err := CBCDecrypt(sealed, key)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("round trip mismatch at %d", size)
		}
	}
	if _, err := CBCDecrypt([]byte{1, 2, 3}, key); err == nil {
		t.Fatal("non-block ciphertext accepted")
	}
	sealed, err := CBCEncrypt([]byte("padding"), key)
	if err != nil {
		t.Fatal(err)
	}
	sealed[len(sealed)-1] ^= 0xff
	if _, err := CBCDecrypt(sealed, key); err == nil {
		t.Fatal("invalid padding accepted")
	}
}

func TestChecksumVectors(t *testing.T) {
	payload := make([]byte, 256)
	for i := range payload {
		payload[i] = byte(i)
	}
	cases := []struct {
		uin     uint32
		payload []byte
		want    uint32
	}{
		{0, nil, 0x4e970913},
		{1, []byte("a"), 0x39d20759},
		{0x12345678, []byte("abc"), 0x69430a30},
		{^uint32(0), payload, 0xf74e868e},
	}
	for _, c := range cases {
		if got := Checksum(c.uin, c.payload); got != c.want {
			t.Fatalf("checksum(%d, %x) = %#x, want %#x", c.uin, c.payload, got, c.want)
		}
	}
}

func TestNoticeVectors(t *testing.T) {
	cases := []struct {
		digest string
		want   uint32
	}{
		{"00000000000000000000000000000000", 1661168143},
		{"ffffffffffffffffffffffffffffffff", 1667433512},
		{"0123456789abcdef0123456789abcdef", 1663058469},
	}
	for _, c := range cases {
		got, err := fromMD5Hex(c.digest)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Fatalf("fromMD5Hex(%s) = %d, want %d", c.digest, got, c.want)
		}
	}
	for input, want := range map[string]uint32{
		"":                          1661159480,
		"a":                         1665223448,
		"abc":                       1668286726,
		"synthetic notice checksum": 1662085121,
	} {
		got, err := NoticeID([]byte(input))
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("NoticeID(%q) = %d, want %d", input, got, want)
		}
	}
	for _, bad := range []string{
		"",
		"0123",
		"FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF",
		"0000000000000000000000000000000g",
	} {
		if _, err := fromMD5Hex(bad); err == nil {
			t.Fatalf("invalid digest %q accepted", bad)
		}
	}
}

func TestVerifyP256Signature(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	data := SHA256([]byte("synthetic transcript"))
	sig, err := ecdsa.SignASN1(rand.Reader, key, SHA256(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyP256Signature(pemText, data, sig); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := VerifyP256Signature(pemText, SHA256([]byte("other")), sig); err == nil {
		t.Fatal("signature accepted for wrong data")
	}
	if err := VerifyP256Signature("not a pem", data, sig); err == nil {
		t.Fatal("invalid PEM accepted")
	}
}
