// Package media implements the bounded native CDN carrier used by media
// uploads and downloads.
package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const (
	// MaxCDNBody bounds one CDN request or reply field envelope.
	MaxCDNBody = 2 << 20
	// MaxTransferBytes is the ordinary media transfer ceiling.
	MaxTransferBytes = 25 << 20
	// MaxNativeUploadBytes is the largest plaintext for the legacy upload path.
	MaxNativeUploadBytes = MaxTransferBytes - 17
	// MaxLargeFileBytes is the largest plaintext for the multiphase large-file path.
	MaxLargeFileBytes = 512 << 20
	// MaxVoiceCDNBytes is the CDN voice download ceiling (16 MiB).
	MaxVoiceCDNBytes = 16 << 20
)

// CdnFields is one ordered key/value CDN payload.
type CdnFields map[string][]byte

// PackCDN encodes fields with the native CDN length prefixes.
func PackCDN(fields CdnFields) ([]byte, error) {
	if len(fields) > 2048 {
		return nil, errors.New("too many CDN fields")
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		if !validCDNKey(key) {
			return nil, errors.New("invalid CDN field key")
		}
		if len(fields[key]) > MaxCDNBody {
			return nil, errors.New("CDN field too large")
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out []byte
	for _, key := range keys {
		value := fields[key]
		if len(out)+8+len(key)+len(value) > MaxCDNBody {
			return nil, errors.New("CDN request exceeds limit")
		}
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], uint32(len(key)))
		out = append(out, length[:]...)
		out = append(out, key...)
		binary.BigEndian.PutUint32(length[:], uint32(len(value)))
		out = append(out, length[:]...)
		out = append(out, value...)
	}
	return out, nil
}

// UnpackCDN decodes one native CDN reply field envelope.
func UnpackCDN(input []byte) (CdnFields, error) {
	if len(input) > MaxCDNBody {
		return nil, errors.New("CDN reply exceeds limit")
	}
	out := make(CdnFields)
	offset := 0
	for offset < len(input) {
		if len(out) >= 256 || offset+4 > len(input) {
			return nil, errors.New("invalid CDN reply")
		}
		keyLength := int(binary.BigEndian.Uint32(input[offset:]))
		offset += 4
		if keyLength <= 0 || keyLength > 128 || offset+keyLength > len(input) {
			return nil, errors.New("invalid CDN reply key")
		}
		key := string(input[offset : offset+keyLength])
		offset += keyLength
		if !validCDNKey(key) {
			return nil, errors.New("invalid CDN reply key")
		}
		if offset+4 > len(input) {
			return nil, errors.New("invalid CDN reply")
		}
		valueLength := int(binary.BigEndian.Uint32(input[offset:]))
		offset += 4
		if valueLength < 0 || valueLength > MaxCDNBody || offset+valueLength > len(input) {
			return nil, errors.New("invalid CDN reply value")
		}
		if _, exists := out[key]; exists {
			return nil, errors.New("duplicate CDN reply key")
		}
		out[key] = append([]byte(nil), input[offset:offset+valueLength]...)
		offset += valueLength
	}
	return out, nil
}

func validCDNKey(key string) bool {
	if key == "" || len(key) > 128 {
		return false
	}
	for i := 0; i < len(key); i++ {
		b := key[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '_' || b == '-' {
			continue
		}
		return false
	}
	return true
}

// EncryptRecipient renders the native @cdn2_ destination marker.
func EncryptRecipient(destination string) (string, error) {
	if destination == "" || len(destination) > 512 || !utf8.ValidString(destination) {
		return "", errors.New("invalid CDN recipient")
	}
	for _, r := range destination {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errors.New("invalid CDN recipient")
		}
	}
	key := []byte("wxusrname2016cdn")
	encrypted, err := encryptCBC([]byte(destination), key, key)
	if err != nil {
		return "", err
	}
	return "@cdn2_" + hex.EncodeToString(encrypted), nil
}

// EncryptECB encrypts one media plaintext with PKCS#7 padding.
func EncryptECB(plaintext, key []byte) ([]byte, error) {
	if len(key) != 16 {
		return nil, errors.New("invalid CDN key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	out := make([]byte, len(padded))
	for offset := 0; offset < len(padded); offset += aes.BlockSize {
		block.Encrypt(out[offset:offset+aes.BlockSize], padded[offset:offset+aes.BlockSize])
	}
	return out, nil
}

// DecryptECB decrypts one CDN media ciphertext with PKCS#7 padding.
func DecryptECB(ciphertext, key []byte) ([]byte, error) {
	if len(key) != 16 || len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 ||
		len(ciphertext) > MaxLargeFileBytes+aes.BlockSize {
		return nil, errors.New("invalid CDN ciphertext")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(ciphertext))
	for offset := 0; offset < len(ciphertext); offset += aes.BlockSize {
		block.Decrypt(out[offset:offset+aes.BlockSize], ciphertext[offset:offset+aes.BlockSize])
	}
	return pkcs7Unpad(out, aes.BlockSize)
}

// EncryptECBNoPad encrypts block-aligned plaintext with AES-128-ECB without padding.
func EncryptECBNoPad(plaintext, key []byte) ([]byte, error) {
	if len(key) != 16 || len(plaintext) == 0 || len(plaintext)%aes.BlockSize != 0 {
		return nil, errors.New("invalid AES-ECB block input")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(plaintext))
	for offset := 0; offset < len(plaintext); offset += aes.BlockSize {
		block.Encrypt(out[offset:offset+aes.BlockSize], plaintext[offset:offset+aes.BlockSize])
	}
	return out, nil
}

// DecryptECBNoPad decrypts block-aligned ciphertext with AES-128-ECB without removing padding.
func DecryptECBNoPad(ciphertext, key []byte) ([]byte, error) {
	if len(key) != 16 || len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("invalid AES-ECB block input")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(ciphertext))
	for offset := 0; offset < len(ciphertext); offset += aes.BlockSize {
		block.Decrypt(out[offset:offset+aes.BlockSize], ciphertext[offset:offset+aes.BlockSize])
	}
	return out, nil
}

func encryptCBC(plaintext, key, iv []byte) ([]byte, error) {
	if len(key) != 16 || len(iv) != 16 {
		return nil, errors.New("invalid CDN key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out, nil
}

func pkcs7Pad(value []byte, blockSize int) []byte {
	padding := blockSize - len(value)%blockSize
	out := make([]byte, len(value)+padding)
	copy(out, value)
	for i := len(value); i < len(out); i++ {
		out[i] = byte(padding)
	}
	return out
}

func pkcs7Unpad(value []byte, blockSize int) ([]byte, error) {
	if len(value) == 0 || len(value)%blockSize != 0 {
		return nil, errors.New("invalid CDN padding")
	}
	padding := int(value[len(value)-1])
	if padding == 0 || padding > blockSize {
		return nil, errors.New("invalid CDN padding")
	}
	for _, b := range value[len(value)-padding:] {
		if int(b) != padding {
			return nil, errors.New("invalid CDN padding")
		}
	}
	return value[:len(value)-padding], nil
}

// HTTPDoer performs one CDN HTTP request. It is injectable for tests.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// CDNClient performs the observed HTTP carrier on port 443.
type CDNClient struct {
	config   wire.CDNConfig
	doer     HTTPDoer
	backoffs []time.Duration

	mu      sync.Mutex
	ipIndex int
	sticky  bool
}

var defaultCDNBackoffs = []time.Duration{
	150 * time.Millisecond,
	400 * time.Millisecond,
	time.Second,
	2 * time.Second,
}

// NewCDNClient validates config and creates a no-proxy, no-redirect client
// with pooled HTTP/1.1 keep-alive connections.
func NewCDNClient(config wire.CDNConfig, timeout time.Duration) (*CDNClient, error) {
	if len(config.AuthKey) == 0 || len(config.AuthKey) > 65536 ||
		config.ClientOSType == "" || len(config.ClientOSType) > 1024 ||
		len(config.ServerIPs) == 0 || len(config.ServerIPs) > 32 {
		return nil, errors.New("invalid CDN config")
	}
	for _, raw := range config.ServerIPs {
		ip := net.ParseIP(raw)
		if ip == nil || ip.To4() == nil || !publicIPv4(ip.To4()) {
			return nil, errors.New("invalid CDN endpoint")
		}
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	connectTimeout := timeout
	if connectTimeout > 10*time.Second {
		connectTimeout = 10 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxIdleConnsPerHost = 1
	transport.IdleConnTimeout = 15 * time.Second
	transport.DialContext = (&net.Dialer{
		Timeout:   connectTimeout,
		KeepAlive: 30 * time.Second,
	}).DialContext
	return &CDNClient{
		config:   config,
		backoffs: defaultCDNBackoffs,
		doer: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (c *CDNClient) withDoer(doer HTTPDoer) *CDNClient {
	c.doer = doer
	return c
}

func (c *CDNClient) withBackoffs(backoffs []time.Duration) *CDNClient {
	c.backoffs = backoffs
	return c
}

func isRetryableCDNStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests ||
		(status >= 500 && status <= 599)
}

func sleepCDNRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Post performs one bounded CDN field exchange with bounded retries and IP
// failover on transient transport or 408/429/5xx HTTP errors. The context
// bounds both HTTP requests and retry backoff waits.
func (c *CDNClient) Post(ctx context.Context, path string, fields CdnFields) (CdnFields, error) {
	sequence, err := cdnSequence(fields)
	if err != nil {
		return nil, err
	}
	if !validCDNPath(path, c.config.UIN, sequence) {
		return nil, errors.New("invalid CDN path")
	}
	body, err := PackCDN(fields)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	ipIndex := c.ipIndex
	sticky := c.sticky
	c.mu.Unlock()
	if ipIndex < 0 || ipIndex >= len(c.config.ServerIPs) {
		ipIndex = 0
	}
	retriedSticky := false
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reply, retryable, preferFailover, err := c.postOnce(ctx, c.config.ServerIPs[ipIndex], path, sequence, body)
		if err == nil {
			c.mu.Lock()
			c.ipIndex = ipIndex
			c.sticky = true
			c.mu.Unlock()
			return reply, nil
		}
		if !retryable || attempt >= len(c.backoffs) || ctx.Err() != nil {
			return nil, err
		}
		if len(c.config.ServerIPs) > 1 {
			if sticky && !preferFailover && !retriedSticky {
				retriedSticky = true
			} else {
				ipIndex = (ipIndex + 1) % len(c.config.ServerIPs)
				sticky = false
				retriedSticky = false
				c.mu.Lock()
				c.ipIndex = ipIndex
				c.sticky = false
				c.mu.Unlock()
			}
		}
		if sleepErr := sleepCDNRetry(ctx, c.backoffs[attempt]); sleepErr != nil {
			return nil, sleepErr
		}
	}
}

func (c *CDNClient) postOnce(ctx context.Context, host, path string, sequence uint32, body []byte) (CdnFields, bool, bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+net.JoinHostPort(host, "443")+path, bytes.NewReader(body))
	if err != nil {
		return nil, false, false, err
	}
	request.Header.Set("Accept", "*/*")
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("User-Agent", "MicroMessenger Client")
	request.Header.Set("C-Seq", strconv.FormatUint(uint64(sequence), 10))
	response, err := c.doer.Do(request)
	if err != nil {
		return nil, ctx.Err() == nil, false, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		if isRetryableCDNStatus(response.StatusCode) {
			return nil, true, true, errors.New("CDN HTTP status")
		}
		return nil, false, false, errors.New("CDN HTTP status")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, MaxCDNBody+1))
	if err != nil {
		return nil, ctx.Err() == nil, false, err
	}
	if len(raw) > MaxCDNBody {
		return nil, false, false, errors.New("CDN reply exceeds limit")
	}
	decoded, err := UnpackCDN(raw)
	if err != nil {
		return nil, false, false, err
	}
	return decoded, false, false, nil
}

func publicIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	a, b, c := v4[0], v4[1], v4[2]
	nonPublic := a == 0 ||
		a == 10 ||
		a == 127 ||
		a >= 224 ||
		(a == 100 && b >= 64 && b <= 127) ||
		(a == 169 && b == 254) ||
		(a == 172 && b >= 16 && b <= 31) ||
		(a == 192 && (b == 0 || b == 168 || (b == 2 && c == 0) || (b == 88 && c == 99))) ||
		(a == 198 && (b == 18 || b == 19 || (b == 51 && c == 100))) ||
		(a == 203 && b == 0 && c == 113)
	return !nonPublic
}

func validCDNPath(path string, uin, sequence uint32) bool {
	switch path {
	case "/uploadv3", "/uploadstorage", "/uploadstoragev4", "/download", "/downloadbig", "/downloadstorage", "/downloadstoragev4":
		return true
	}
	return isLargeFileCDNPath(path, uin, sequence)
}

func isLargeFileCDNPath(path string, uin, sequence uint32) bool {
	if sequence == 0 || uin == 0 || len(path) == 0 || path[0] != '/' {
		return false
	}
	// /cdn/<uin>/<seq>/<4|5|7>/<apply|uploadblock|fin|complete>
	var parts [6]string
	n := 0
	start := 0
	for i := 0; i <= len(path); i++ {
		if i == len(path) || path[i] == '/' {
			if n >= len(parts) {
				return false
			}
			parts[n] = path[start:i]
			n++
			start = i + 1
		}
	}
	if n != 6 || parts[0] != "" || parts[1] != "cdn" ||
		parts[2] != strconv.FormatUint(uint64(uin), 10) ||
		parts[3] != strconv.FormatUint(uint64(sequence), 10) {
		return false
	}
	switch parts[4] {
	case "4", "5", "7":
	default:
		return false
	}
	switch parts[5] {
	case "apply", "uploadblock", "fin", "complete":
		return true
	default:
		return false
	}
}

func cdnSequence(fields CdnFields) (uint32, error) {
	raw, ok := fields["seq"]
	if !ok || len(raw) == 0 || len(raw) > 16 {
		return 0, errors.New("invalid CDN sequence")
	}
	value, err := strconv.ParseUint(string(raw), 10, 32)
	if err != nil || value == 0 {
		return 0, errors.New("invalid CDN sequence")
	}
	return uint32(value), nil
}
