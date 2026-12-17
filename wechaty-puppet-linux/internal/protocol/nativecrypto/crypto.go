// Package nativecrypto implements the primitives used by the native WeChat
// protocol. It is a Go port of the public Rust implementation in
// agent-wechat's wechat-protocol crate.
package nativecrypto

import (
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
)

// MaxMessageBytes re-exports the shared protocol message bound.
const MaxMessageBytes = limits.MaxMessageBytes

// FillRandom fills b with cryptographically secure random bytes.
func FillRandom(b []byte) error {
	_, err := io.ReadFull(rand.Reader, b)
	return err
}

// RandomBytes returns n random bytes.
func RandomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if err := FillRandom(b); err != nil {
		return nil, err
	}
	return b, nil
}

// SHA256 returns the SHA-256 digest of b.
func SHA256(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// MD5 returns the MD5 digest of b.
func MD5(b []byte) []byte {
	sum := md5.Sum(b)
	return sum[:]
}

// HMAC returns HMAC-SHA-256(key, input).
func HMAC(key, input []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(input)
	return m.Sum(nil)
}

// Expand implements the HKDF-Expand step used by the native protocol. The
// caller supplies the already-extracted PRK as secret; this function performs
// no HKDF-Extract.
func Expand(secret, info []byte, size int) ([]byte, error) {
	if size <= 0 || size > 255*32 {
		return nil, errors.New("invalid HKDF size")
	}
	out := make([]byte, 0, size)
	var last []byte
	for i := 1; i <= 255 && len(out) < size; i++ {
		msg := make([]byte, 0, len(last)+len(info)+1)
		msg = append(msg, last...)
		msg = append(msg, info...)
		msg = append(msg, byte(i))
		last = HMAC(secret, msg)
		out = append(out, last...)
	}
	return out[:size], nil
}

// HKDFSHA256 implements RFC 5869 HKDF-Extract + HKDF-Expand with SHA-256.
func HKDFSHA256(salt, ikm, info []byte, size int) ([]byte, error) {
	if len(salt) == 0 {
		salt = make([]byte, 32)
	}
	prk := HMAC(salt, ikm)
	defer Zero(prk)
	return Expand(prk, info, size)
}

// Deflate compresses plain with zlib at the default level.
func Deflate(plain []byte) ([]byte, error) {
	if len(plain) > MaxMessageBytes {
		return nil, errors.New("plaintext too large")
	}
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	if _, err := w.Write(plain); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Inflate decompresses a zlib stream with a bounded output size.
func Inflate(zipped []byte) ([]byte, error) {
	r, err := zlib.NewReader(bytes.NewReader(zipped))
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(r, MaxMessageBytes+1)); err != nil {
		return nil, err
	}
	if buf.Len() > MaxMessageBytes {
		return nil, errors.New("decompression limit exceeded")
	}
	return buf.Bytes(), nil
}

// GCMSeal encrypts plain with AES-GCM and returns ciphertext and tag
// separately, matching the native record layout.
func GCMSeal(key, nonce, aad, plain []byte) (ciphertext, tag []byte, err error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, nil, err
	}
	if len(nonce) != 12 {
		return nil, nil, errors.New("invalid GCM nonce")
	}
	sealed := gcm.Seal(nil, nonce, plain, aad)
	n := len(sealed) - 16
	return sealed[:n], sealed[n:], nil
}

// GCMOpen decrypts an AES-GCM ciphertext with a detached tag.
func GCMOpen(key, nonce, aad, ciphertext, tag []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != 12 || len(tag) != 16 {
		return nil, errors.New("invalid GCM envelope")
	}
	sealed := make([]byte, 0, len(ciphertext)+len(tag))
	sealed = append(sealed, ciphertext...)
	sealed = append(sealed, tag...)
	return gcm.Open(nil, nonce, sealed, aad)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	switch len(key) {
	case 16, 24, 32:
	default:
		return nil, errors.New("invalid GCM key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// EnvelopeSeal compresses plain, encrypts it with AES-GCM, and appends the IV
// and tag as expected by the native business envelope.
func EnvelopeSeal(plain, key, aad, iv []byte) ([]byte, error) {
	if len(key) != 24 {
		return nil, errors.New("expected AES-192 key")
	}
	if len(iv) != 12 {
		return nil, errors.New("invalid envelope IV")
	}
	zipped, err := Deflate(plain)
	if err != nil {
		return nil, err
	}
	body, tag, err := GCMSeal(key, iv, aad, zipped)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(body)+28)
	out = append(out, body...)
	out = append(out, iv...)
	out = append(out, tag...)
	return out, nil
}

// EnvelopeOpen reverses EnvelopeSeal.
func EnvelopeOpen(input, key, aad []byte) ([]byte, error) {
	if len(input) < 29 || len(input) > MaxMessageBytes+65536 {
		return nil, errors.New("invalid encrypted envelope")
	}
	n := len(input)
	zipped, err := GCMOpen(key, input[n-28:n-16], aad, input[:n-28], input[n-16:])
	if err != nil {
		return nil, err
	}
	return Inflate(zipped)
}

// CBCEncrypt encrypts plain with AES-128-CBC using PKCS#7 padding. The key is
// zero-padded or truncated to 16 bytes and reused as the IV, matching the
// native implementation.
func CBCEncrypt(plain, key []byte) ([]byte, error) {
	if len(key) == 0 || len(key) > 65536 {
		return nil, errors.New("invalid origin key")
	}
	if len(plain) > MaxMessageBytes+65536 {
		return nil, errors.New("CBC body too large")
	}
	normalized := normalizeKey(key)
	block, err := aes.NewCipher(normalized)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plain, aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, normalized).CryptBlocks(out, padded)
	return out, nil
}

// CBCDecrypt reverses CBCEncrypt and rejects invalid padding.
func CBCDecrypt(ciphertext, key []byte) ([]byte, error) {
	if len(key) == 0 || len(key) > 65536 {
		return nil, errors.New("invalid origin key")
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("invalid CBC ciphertext")
	}
	normalized := normalizeKey(key)
	block, err := aes.NewCipher(normalized)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, normalized).CryptBlocks(out, ciphertext)
	return pkcs7Unpad(out, aes.BlockSize)
}

func normalizeKey(key []byte) []byte {
	var out [16]byte
	copy(out[:], key)
	return out[:]
}

func pkcs7Pad(plain []byte, blockSize int) []byte {
	n := blockSize - len(plain)%blockSize
	out := make([]byte, len(plain)+n)
	copy(out, plain)
	for i := len(plain); i < len(out); i++ {
		out[i] = byte(n)
	}
	return out
}

func pkcs7Unpad(padded []byte, blockSize int) ([]byte, error) {
	if len(padded) == 0 || len(padded)%blockSize != 0 {
		return nil, errors.New("invalid padding")
	}
	n := int(padded[len(padded)-1])
	if n == 0 || n > blockSize || n > len(padded) {
		return nil, errors.New("invalid padding")
	}
	for _, b := range padded[len(padded)-n:] {
		if int(b) != n {
			return nil, errors.New("invalid padding")
		}
	}
	return padded[:len(padded)-n], nil
}

// ECDHKey is an ephemeral or static elliptic-curve key used for native ECDH.
type ECDHKey struct {
	curve elliptic.Curve
	priv  *ecdsa.PrivateKey
}

// GenerateP256 creates a P-256 key.
func GenerateP256() (*ECDHKey, error) {
	return generate(elliptic.P256())
}

// GenerateP224 creates a P-224 key. P-224 is used by the native manual-auth
// credential exchange.
func GenerateP224() (*ECDHKey, error) {
	return generate(elliptic.P224())
}

func generate(curve elliptic.Curve) (*ECDHKey, error) {
	priv, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		return nil, err
	}
	return &ECDHKey{curve: curve, priv: priv}, nil
}

// FromPrivateP256 reconstructs a P-256 key from a scalar. It is used by
// deterministic protocol vectors and tests.
func FromPrivateP256(d []byte) (*ECDHKey, error) {
	return fromPrivate(elliptic.P256(), d)
}

// FromPrivateP224 reconstructs a P-224 key from a scalar.
func FromPrivateP224(d []byte) (*ECDHKey, error) {
	return fromPrivate(elliptic.P224(), d)
}

// fromPrivate reconstructs a key from a scalar. It is used by deterministic
// protocol vectors and tests.
func fromPrivate(curve elliptic.Curve, d []byte) (*ECDHKey, error) {
	k := new(big.Int).SetBytes(d)
	if k.Sign() <= 0 || k.Cmp(curve.Params().N) >= 0 {
		return nil, errors.New("invalid private scalar")
	}
	//nolint:staticcheck // P-224 is required by the native protocol; crypto/ecdh does not support it.
	x, y := curve.ScalarBaseMult(d)
	return &ECDHKey{
		curve: curve,
		priv: &ecdsa.PrivateKey{
			PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y},
			D:         k,
		},
	}, nil
}

// Zero overwrites the private scalar. It does not clear the public key.
func (k *ECDHKey) Zero() {
	if k == nil || k.priv == nil || k.priv.D == nil {
		return
	}
	k.priv.D.SetInt64(0)
}

// Public returns the uncompressed SEC1 point encoding used on the wire.
func (k *ECDHKey) Public() []byte {
	//nolint:staticcheck // See the P-224 note above.
	return elliptic.Marshal(k.curve, k.priv.PublicKey.X, k.priv.PublicKey.Y)
}

// Derive returns the fixed-width X coordinate of the shared secret with peer.
func (k *ECDHKey) Derive(peer []byte) ([]byte, error) {
	//nolint:staticcheck // See the P-224 note above.
	x, y := elliptic.Unmarshal(k.curve, peer)
	if x == nil || y == nil {
		return nil, errors.New("invalid peer point")
	}
	//nolint:staticcheck // See the P-224 note above.
	if !k.curve.IsOnCurve(x, y) {
		return nil, errors.New("peer point is not on curve")
	}
	//nolint:staticcheck // See the P-224 note above.
	sx, _ := k.curve.ScalarMult(x, y, k.priv.D.Bytes())
	if sx == nil {
		return nil, errors.New("shared secret is the point at infinity")
	}
	size := (k.curve.Params().BitSize + 7) / 8
	return sx.FillBytes(make([]byte, size)), nil
}

// VerifyP256Signature verifies a DER-encoded ECDSA signature over data using a
// PEM-encoded P-256 public key. The native implementation hashes data with
// SHA-256, so callers pass the protocol digest as data.
func VerifyP256Signature(pemText string, data, signature []byte) error {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return errors.New("invalid PEM public key")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return fmt.Errorf("parse public key: %w", err)
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return errors.New("unsupported signature pin curve")
	}
	if !ecdsa.VerifyASN1(pub, SHA256(data), signature) {
		return errors.New("pinned server signature verification failed")
	}
	return nil
}

// Checksum implements the native business checksum for a UIN and payload.
func Checksum(uin uint32, payload []byte) uint32 {
	var uinBE [4]byte
	uinBE[0] = byte(uin >> 24)
	uinBE[1] = byte(uin >> 16)
	uinBE[2] = byte(uin >> 8)
	uinBE[3] = byte(uin)
	input := make([]byte, 4, 4+16)
	input[0] = byte(len(payload) >> 24)
	input[1] = byte(len(payload) >> 16)
	input[2] = byte(len(payload) >> 8)
	input[3] = byte(len(payload))
	input = append(input, MD5(uinBE[:])...)
	prefix := MD5(input)
	a := uint32(1)
	b := uint32(0)
	for _, v := range prefix {
		a = (a + uint32(v)) % 65521
		b = (b + a) % 65521
	}
	for _, v := range payload {
		a = (a + uint32(v)) % 65521
		b = (b + a) % 65521
	}
	return b<<16 | a
}

// Zero overwrites b. Go's garbage collector may still have copies, so this is
// best-effort hygiene, not a guarantee.
func Zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// BigIntBytes returns the fixed-width big-endian encoding of n.
func BigIntBytes(n *big.Int, size int) []byte {
	return n.FillBytes(make([]byte, size))
}
