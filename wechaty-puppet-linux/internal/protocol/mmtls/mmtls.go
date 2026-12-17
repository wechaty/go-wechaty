// Package mmtls implements the authenticated MMTLS transport used by the
// native WeChat client. It is a Go port of agent-wechat's public Rust
// implementation.
package mmtls

import (
	"context"
	"crypto/hmac"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
)

// Version is the MMTLS protocol version.
const Version uint16 = 0xf104

var (
	// ErrDeadlineExceeded reports that an MMTLS operation ran out of time.
	ErrDeadlineExceeded = errors.New("MMTLS deadline exceeded")
	// ErrConnectionClosed reports that the peer closed the connection.
	ErrConnectionClosed = errors.New("MMTLS connection closed")
	// ErrUnsupportedHost reports a host outside the supported WeChat domains.
	ErrUnsupportedHost = errors.New("unsupported native server host")
	// ErrUnsupportedRoute reports a short-link path outside the supported CGIs.
	ErrUnsupportedRoute = errors.New("unsupported native route")
	// ErrUnsupportedPin reports an unoffered MMTLS certificate version.
	ErrUnsupportedPin = errors.New("unsupported MMTLS certificate version")
)

// Cursor is a bounded big-endian reader.
type Cursor struct {
	bytes  []byte
	offset int
}

// NewCursor returns a cursor over bytes.
func NewCursor(bytes []byte) *Cursor { return &Cursor{bytes: bytes} }

// Take returns the next n bytes.
func (c *Cursor) Take(n int) ([]byte, error) {
	if n < 0 || n > len(c.bytes)-c.offset {
		return nil, errors.New("truncated structure")
	}
	b := c.bytes[c.offset : c.offset+n]
	c.offset += n
	return b, nil
}

// Uint reads an n-byte big-endian integer.
func (c *Cursor) Uint(n int) (uint64, error) {
	if n < 0 || n > 8 {
		return 0, errors.New("integer too wide")
	}
	b, err := c.Take(n)
	if err != nil {
		return 0, err
	}
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	return v, nil
}

// Sized reads a big-endian length prefix and then that many bytes.
func (c *Cursor) Sized(width int) ([]byte, error) {
	n, err := c.Uint(width)
	if err != nil {
		return nil, err
	}
	if n > uint64(len(c.bytes)-c.offset) {
		return nil, errors.New("truncated structure")
	}
	return c.Take(int(n))
}

// End ensures the cursor consumed every byte.
func (c *Cursor) End() error {
	if c.offset != len(c.bytes) {
		return errors.New("trailing structure bytes")
	}
	return nil
}

// Section prefixes b with a u32 length.
func Section(b []byte) []byte {
	out := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(out, uint32(len(b)))
	copy(out[4:], b)
	return out
}

func sized(b []byte) ([]byte, error) {
	if len(b) > 65535 {
		return nil, errors.New("section too large")
	}
	out := make([]byte, 2+len(b))
	binary.BigEndian.PutUint16(out, uint16(len(b)))
	copy(out[2:], b)
	return out, nil
}

// Record is one MMTLS record.
type Record struct {
	Header [5]byte
	Body   []byte
}

// Frame creates a plaintext MMTLS record.
func Frame(kind byte, body []byte) ([]byte, error) {
	if kind < 0x15 || kind > 0x19 || len(body) > 65535 {
		return nil, errors.New("invalid MMTLS record")
	}
	out := make([]byte, 5+len(body))
	out[0] = kind
	binary.BigEndian.PutUint16(out[1:3], Version)
	binary.BigEndian.PutUint16(out[3:5], uint16(len(body)))
	copy(out[5:], body)
	return out, nil
}

// Nonce derives the AES-GCM nonce from the IV and sequence number.
func Nonce(iv []byte, sequence uint64) ([12]byte, error) {
	var out [12]byte
	if len(iv) != 12 {
		return out, errors.New("invalid IV")
	}
	copy(out[:], iv)
	var seq [8]byte
	binary.BigEndian.PutUint64(seq[:], sequence)
	for i, v := range seq {
		out[i+4] ^= v
	}
	return out, nil
}

// Seal encrypts plain into an authenticated MMTLS record.
func Seal(kind byte, plain, key, iv []byte, sequence uint64) ([]byte, error) {
	if len(plain) > limits.MaxRecordPlaintext {
		return nil, errors.New("MMTLS plaintext too large")
	}
	header := make([]byte, 5)
	header[0] = kind
	binary.BigEndian.PutUint16(header[1:3], Version)
	binary.BigEndian.PutUint16(header[3:5], uint16(len(plain)+16))
	aad := make([]byte, 8, 13)
	binary.BigEndian.PutUint64(aad, sequence)
	aad = append(aad, header...)
	nonce, err := Nonce(iv, sequence)
	if err != nil {
		return nil, err
	}
	ciphertext, tag, err := nativecrypto.GCMSeal(key, nonce[:], aad, plain)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, 5+len(ciphertext)+16)
	out = append(out, header...)
	out = append(out, ciphertext...)
	out = append(out, tag...)
	return out, nil
}

// Open authenticates and decrypts an MMTLS record.
func Open(record Record, key, iv []byte, sequence uint64) ([]byte, error) {
	if len(record.Body) < 16 {
		return nil, errors.New("missing authentication tag")
	}
	n := len(record.Body) - 16
	aad := make([]byte, 8, 13)
	binary.BigEndian.PutUint64(aad, sequence)
	aad = append(aad, record.Header[:]...)
	nonce, err := Nonce(iv, sequence)
	if err != nil {
		return nil, err
	}
	return nativecrypto.GCMOpen(key, nonce[:], aad, record.Body[:n], record.Body[n:])
}

type traffic struct {
	clientKey []byte
	serverKey []byte
	clientIV  []byte
	serverIV  []byte
}

func expandTraffic(secret []byte, label string, transcript []byte) (traffic, error) {
	info := append([]byte(label), nativecrypto.SHA256(transcript)...)
	b, err := nativecrypto.Expand(secret, info, 56)
	if err != nil {
		return traffic{}, err
	}
	return traffic{
		clientKey: b[:16],
		serverKey: b[16:32],
		clientIV:  b[32:44],
		serverIV:  b[44:],
	}, nil
}

func handshakeSecret(shared []byte) ([]byte, error) {
	if len(shared) != 32 {
		return nil, errors.New("invalid MMTLS P256 shared secret width")
	}
	return nativecrypto.SHA256(shared), nil
}

func signedPayload(bytes []byte, kind byte) ([]byte, error) {
	top := NewCursor(bytes)
	body, err := top.Sized(4)
	if err != nil {
		return nil, err
	}
	if err := top.End(); err != nil {
		return nil, err
	}
	c := NewCursor(body)
	v, err := c.Uint(1)
	if err != nil {
		return nil, err
	}
	if v != uint64(kind) {
		return nil, errors.New("unexpected handshake message")
	}
	value, err := c.Sized(2)
	if err != nil {
		return nil, err
	}
	if err := c.End(); err != nil {
		return nil, err
	}
	return append([]byte(nil), value...), nil
}

// Ticket is a short-link resumption ticket.
type Ticket struct {
	Kind     byte
	Lifetime uint32
	Reserved uint32
	Nonce    []byte
	Opaque   []byte
}

func parseTickets(input []byte) ([]Ticket, error) {
	top := NewCursor(input)
	b, err := top.Sized(4)
	if err != nil {
		return nil, err
	}
	if err := top.End(); err != nil {
		return nil, err
	}
	c := NewCursor(b)
	if kind, err := c.Uint(1); err != nil || kind != 4 {
		return nil, errors.New("expected tickets")
	}
	count, err := c.Uint(1)
	if err != nil || count < 1 || count > 4 {
		return nil, errors.New("invalid ticket count")
	}
	out := make([]Ticket, 0, count)
	for i := uint64(0); i < count; i++ {
		raw, err := c.Sized(4)
		if err != nil {
			return nil, err
		}
		t := NewCursor(raw)
		kind, err := t.Uint(1)
		if err != nil {
			return nil, err
		}
		lifetime, err := t.Uint(4)
		if err != nil {
			return nil, err
		}
		if _, err := t.Sized(2); err != nil {
			return nil, err
		}
		reserved, err := t.Uint(4)
		if err != nil {
			return nil, err
		}
		nonce, err := t.Sized(2)
		if err != nil {
			return nil, err
		}
		opaque, err := t.Sized(2)
		if err != nil {
			return nil, err
		}
		if err := t.End(); err != nil {
			return nil, err
		}
		if len(nonce) != 12 || len(opaque) == 0 {
			return nil, errors.New("invalid shortlink ticket")
		}
		out = append(out, Ticket{
			Kind:     byte(kind),
			Lifetime: uint32(lifetime),
			Reserved: uint32(reserved),
			Nonce:    append([]byte(nil), nonce...),
			Opaque:   append([]byte(nil), opaque...),
		})
	}
	if err := c.End(); err != nil {
		return nil, err
	}
	return out, nil
}

// ShortSession is the access PSK and ticket used for one short-link exchange.
type ShortSession struct {
	AccessPSK []byte
	Ticket    Ticket
}

// Pin is a public MMTLS server certificate pin.
type Pin struct {
	Version  uint32 `json:"version"`
	ECDSAPEM string `json:"ecdsaPEM"`
}

type pinsFile struct {
	Profiles []Pin `json:"profiles"`
}

//go:embed pins.json
var defaultPinsJSON []byte

// DefaultPins returns the pinned MMTLS verification keys.
func DefaultPins() ([]Pin, error) {
	var f pinsFile
	if err := json.Unmarshal(defaultPinsJSON, &f); err != nil {
		return nil, err
	}
	return f.Profiles, nil
}

// Options configures an MMTLS session and short-link exchange.
type Options struct {
	Timeout       time.Duration
	ReceiveBudget int
	Pins          []Pin
	DialContext   func(ctx context.Context, network, address string) (net.Conn, error)
	HTTPClient    *http.Client
}

func (o Options) normalized() (Options, error) {
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	if o.Timeout <= 0 || o.Timeout > 120*time.Second {
		return Options{}, errors.New("invalid MMTLS timeout")
	}
	if o.ReceiveBudget == 0 {
		o.ReceiveBudget = limits.MaxReceiveBudget
	}
	if o.ReceiveBudget < 1024 || o.ReceiveBudget > limits.MaxReceiveBudget {
		return Options{}, errors.New("invalid receive budget")
	}
	if o.Pins == nil {
		pins, err := DefaultPins()
		if err != nil {
			return Options{}, err
		}
		o.Pins = pins
	}
	if o.DialContext == nil {
		d := &net.Dialer{Timeout: o.Timeout}
		o.DialContext = d.DialContext
	}
	return o, nil
}

// ValidateHost accepts only the supported official WeChat suffixes.
func ValidateHost(name string) error {
	valid := name != "" && len(name) <= 253
	if valid {
		for i := 0; i < len(name); i++ {
			if name[i] >= 0x80 {
				valid = false
				break
			}
		}
	}
	if valid {
		parts := splitHost(name)
		for _, s := range parts {
			if s == "" || len(s) > 63 {
				valid = false
				break
			}
			for i := 0; i < len(s); i++ {
				c := s[i]
				if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
					valid = false
					break
				}
			}
			if !valid || s[0] == '-' || s[len(s)-1] == '-' {
				valid = false
				break
			}
		}
	}
	if !valid || (!hasSuffix(name, ".wechat.com") && !hasSuffix(name, ".weixin.qq.com")) {
		return ErrUnsupportedHost
	}
	return nil
}

func splitHost(name string) []string {
	var out []string
	start := 0
	for i := 0; i < len(name); i++ {
		if name[i] == '.' {
			out = append(out, name[start:i])
			start = i + 1
		}
	}
	return append(out, name[start:])
}

func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

// Session is an established MMTLS long-link session.
type Session struct {
	mu          sync.Mutex
	receiveMu   sync.Mutex
	sendMu      sync.Mutex
	conn        net.Conn
	timeout     time.Duration
	budget      int
	received    int
	pending     []byte
	Short       ShortSession
	CertRegion  uint32
	CertVersion uint32
	traffic     traffic
	outgoing    uint64
	incoming    uint64
	application *LonglinkDecoder
	closed      bool
}

type serverHello struct {
	keyID   uint32
	point   []byte
	region  uint32
	version uint32
}

func parseServerHello(bytes []byte) (serverHello, error) {
	top := NewCursor(bytes)
	body, err := top.Sized(4)
	if err != nil {
		return serverHello{}, err
	}
	if err := top.End(); err != nil {
		return serverHello{}, err
	}
	b := NewCursor(body)
	if v, err := b.Uint(1); err != nil || v != 2 {
		return serverHello{}, errors.New("unsupported ServerHello")
	}
	versionLe, err := b.Take(2)
	if err != nil || binary.LittleEndian.Uint16(versionLe) != Version {
		return serverHello{}, errors.New("unsupported ServerHello")
	}
	if v, err := b.Uint(2); err != nil || v != 0xc02b {
		return serverHello{}, errors.New("unsupported ServerHello")
	}
	if _, err := b.Take(32); err != nil {
		return serverHello{}, err
	}
	extensions, err := b.Sized(4)
	if err != nil {
		return serverHello{}, err
	}
	if err := b.End(); err != nil {
		return serverHello{}, err
	}
	e := NewCursor(extensions)
	count, err := e.Uint(1)
	if err != nil {
		return serverHello{}, err
	}
	var share *struct {
		id    uint32
		point []byte
	}
	var cert *struct {
		region  uint32
		version uint32
	}
	seen := make(map[uint64]bool)
	for i := uint64(0); i < count; i++ {
		raw, err := e.Sized(4)
		if err != nil {
			return serverHello{}, err
		}
		x := NewCursor(raw)
		kind, err := x.Uint(2)
		if err != nil {
			return serverHello{}, err
		}
		if seen[kind] {
			return serverHello{}, errors.New("duplicate extension")
		}
		seen[kind] = true
		switch kind {
		case 0x11:
			id, err := x.Uint(4)
			if err != nil {
				return serverHello{}, err
			}
			point, err := x.Sized(2)
			if err != nil {
				return serverHello{}, err
			}
			if len(point) != 65 || point[0] != 4 {
				return serverHello{}, errors.New("invalid ECDH point")
			}
			if err := x.End(); err != nil {
				return serverHello{}, err
			}
			share = &struct {
				id    uint32
				point []byte
			}{uint32(id), append([]byte(nil), point...)}
		case 0x13:
			region, err := x.Uint(4)
			if err != nil {
				return serverHello{}, err
			}
			version, err := x.Uint(4)
			if err != nil {
				return serverHello{}, err
			}
			if err := x.End(); err != nil {
				return serverHello{}, err
			}
			cert = &struct {
				region  uint32
				version uint32
			}{uint32(region), uint32(version)}
		}
	}
	if err := e.End(); err != nil {
		return serverHello{}, err
	}
	if share == nil || cert == nil {
		return serverHello{}, errors.New("missing ServerHello selection")
	}
	return serverHello{
		keyID:   share.id,
		point:   share.point,
		region:  cert.region,
		version: cert.version,
	}, nil
}

// Connect performs the pinned MMTLS handshake and returns a ready session.
func Connect(ctx context.Context, host string, opts Options) (*Session, error) {
	opts, err := opts.normalized()
	if err != nil {
		return nil, err
	}
	if err := ValidateHost(host); err != nil {
		return nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	conn, err := opts.DialContext(dialCtx, "tcp", net.JoinHostPort(host, "80"))
	if err != nil {
		return nil, fmt.Errorf("native connection failed: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	deadline := time.Now().Add(opts.Timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	keys := make([]*nativecrypto.ECDHKey, 2)
	defer func() {
		for _, key := range keys {
			if key != nil {
				key.Zero()
			}
		}
	}()
	var shares []byte
	for i := range keys {
		keys[i], err = nativecrypto.GenerateP256()
		if err != nil {
			return nil, fmt.Errorf("MMTLS key generation: %w", err)
		}
		point := keys[i].Public()
		pointSized, err := sized(point)
		if err != nil {
			return nil, err
		}
		shares = append(shares, Section(append(uint32Bytes(uint32(i+5)), pointSized...))...)
	}
	extra := []byte{0, 0, 0, 0, 2}
	extra = append(extra, uint32Bytes(5)...)
	extra = append(extra, uint32Bytes(1000)...)
	extension := Section(append(append(append(uint16Bytes(0x10), 2), shares...), extra...))
	randomHello, err := nativecrypto.RandomBytes(32)
	if err != nil {
		return nil, err
	}
	hello := Section(concat(
		[]byte{1},
		uint16LeBytes(Version),
		[]byte{1},
		uint16Bytes(0xc02b),
		randomHello,
		uint32Bytes(unixTime()),
		Section(append([]byte{1}, extension...)),
	))
	helloFrame, err := Frame(0x16, hello)
	if err != nil {
		return nil, err
	}
	if err := writeAll(conn, helloFrame, deadline); err != nil {
		return nil, err
	}

	received := 0
	serverRecord, err := readRecord(conn, deadline, &received, opts.ReceiveBudget)
	if err != nil {
		return nil, err
	}
	if serverRecord.Header[0] != 0x16 {
		return nil, errors.New("expected handshake")
	}
	server, err := parseServerHello(serverRecord.Body)
	if err != nil {
		return nil, err
	}
	if server.keyID < 5 || server.keyID > 6 {
		return nil, errors.New("unoffered key")
	}
	shared, err := keys[server.keyID-5].Derive(server.point)
	if err != nil {
		return nil, fmt.Errorf("MMTLS shared secret derivation: %w", err)
	}
	secret, err := handshakeSecret(shared)
	nativecrypto.Zero(shared)
	if err != nil {
		return nil, err
	}
	transcript := concat(hello, serverRecord.Body)
	handshake, err := expandTraffic(secret, "handshake key expansion", transcript)
	if err != nil {
		return nil, err
	}
	signatureRecord, err := readRecord(conn, deadline, &received, opts.ReceiveBudget)
	if err != nil {
		return nil, err
	}
	if signatureRecord.Header[0] != 0x16 {
		return nil, errors.New("expected signature record")
	}
	signatureBody, err := Open(signatureRecord, handshake.serverKey, handshake.serverIV, 1)
	if err != nil {
		return nil, fmt.Errorf("MMTLS signature record authentication: %w", err)
	}
	signature, err := signedPayload(signatureBody, 0x0f)
	if err != nil {
		return nil, err
	}
	var pin *Pin
	for i := range opts.Pins {
		if opts.Pins[i].Version == server.version {
			pin = &opts.Pins[i]
			break
		}
	}
	if pin == nil {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedPin, server.version)
	}
	if server.version != 5 && server.version != 1000 {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedPin, server.version)
	}
	if err := nativecrypto.VerifyP256Signature(pin.ECDSAPEM, nativecrypto.SHA256(transcript), signature); err != nil {
		return nil, fmt.Errorf("MMTLS signature verification: %w", err)
	}
	transcript = append(transcript, signatureBody...)

	ticketRecord, err := readRecord(conn, deadline, &received, opts.ReceiveBudget)
	if err != nil {
		return nil, err
	}
	if ticketRecord.Header[0] != 0x16 {
		return nil, errors.New("expected ticket record")
	}
	ticketBody, err := Open(ticketRecord, handshake.serverKey, handshake.serverIV, 2)
	if err != nil {
		return nil, fmt.Errorf("MMTLS ticket record authentication: %w", err)
	}
	tickets, err := parseTickets(ticketBody)
	if err != nil {
		return nil, err
	}
	accessPSK, err := nativecrypto.Expand(
		secret,
		append([]byte("PSK_ACCESS"), nativecrypto.SHA256(transcript)...),
		32,
	)
	if err != nil {
		return nil, err
	}
	transcript = append(transcript, ticketBody...)

	finishedRecord, err := readRecord(conn, deadline, &received, opts.ReceiveBudget)
	if err != nil {
		return nil, err
	}
	if finishedRecord.Header[0] != 0x16 {
		return nil, errors.New("expected Finished")
	}
	finishedPlain, err := Open(finishedRecord, handshake.serverKey, handshake.serverIV, 3)
	if err != nil {
		return nil, fmt.Errorf("MMTLS finished record authentication: %w", err)
	}
	finished, err := signedPayload(finishedPlain, 0x14)
	if err != nil {
		return nil, err
	}
	expected, err := nativecrypto.Expand(secret, []byte("server finished"), 32)
	if err != nil {
		return nil, err
	}
	expected = nativecrypto.HMAC(expected, nativecrypto.SHA256(transcript))
	if !hmac.Equal(finished, expected) {
		return nil, errors.New("server Finished verification failed")
	}
	clientFinishedKey, err := nativecrypto.Expand(secret, []byte("client finished"), 32)
	if err != nil {
		return nil, err
	}
	clientFinished := nativecrypto.HMAC(clientFinishedKey, nativecrypto.SHA256(transcript))
	clientFinishSized, err := sized(clientFinished)
	if err != nil {
		return nil, err
	}
	clientRecord, err := Seal(0x16, Section(concat([]byte{0x14}, clientFinishSized)), handshake.clientKey, handshake.clientIV, 1)
	if err != nil {
		return nil, err
	}
	if err := writeAll(conn, clientRecord, deadline); err != nil {
		return nil, err
	}

	expanded, err := nativecrypto.Expand(
		secret,
		append([]byte("expanded secret"), nativecrypto.SHA256(transcript)...),
		32,
	)
	if err != nil {
		return nil, err
	}
	application, err := expandTraffic(expanded, "application data key expansion", transcript)
	nativecrypto.Zero(secret)
	nativecrypto.Zero(expanded)
	if err != nil {
		return nil, err
	}
	noop, err := PackLonglink(6, ^uint32(0), nil)
	if err != nil {
		return nil, err
	}
	noopRecord, err := Seal(0x17, noop, application.clientKey, application.clientIV, 2)
	if err != nil {
		return nil, fmt.Errorf("MMTLS noop record sealing: %w", err)
	}
	if err := writeAll(conn, noopRecord, deadline); err != nil {
		return nil, err
	}
	replyRecord, err := readRecord(conn, deadline, &received, opts.ReceiveBudget)
	if err != nil {
		return nil, err
	}
	if replyRecord.Header[0] != 0x17 {
		return nil, errors.New("expected NOOP reply")
	}
	replyPlain, err := Open(replyRecord, application.serverKey, application.serverIV, 4)
	if err != nil {
		return nil, fmt.Errorf("MMTLS noop record authentication: %w", err)
	}
	reply, err := UnpackLonglink(replyPlain)
	if err != nil {
		return nil, err
	}
	if reply.Command != 0x3b9aca06 || reply.Sequence != ^uint32(0) || len(reply.Payload) != 0 {
		return nil, errors.New("unexpected NOOP reply")
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ok = true
	_ = conn.SetDeadline(time.Time{})
	return &Session{
		conn:        conn,
		timeout:     opts.Timeout,
		budget:      opts.ReceiveBudget,
		received:    received,
		Short:       ShortSession{AccessPSK: accessPSK, Ticket: tickets[0]},
		CertRegion:  server.region,
		CertVersion: server.version,
		traffic:     application,
		outgoing:    3,
		incoming:    5,
		application: NewLonglinkDecoder(),
	}, nil
}

// Close closes the underlying connection and overwrites session secrets. It is
// safe to call while a receive or send is in flight.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	nativecrypto.Zero(s.traffic.clientKey)
	nativecrypto.Zero(s.traffic.serverKey)
	nativecrypto.Zero(s.traffic.clientIV)
	nativecrypto.Zero(s.traffic.serverIV)
	nativecrypto.Zero(s.Short.AccessPSK)
	nativecrypto.Zero(s.Short.Ticket.Opaque)
	s.mu.Unlock()
	return s.conn.Close()
}

// SendApplication sends one encrypted long-link packet.
func (s *Session) SendApplication(command, sequence uint32, payload []byte) error {
	packet, err := PackLonglink(command, sequence, payload)
	if err != nil {
		return err
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrConnectionClosed
	}
	record, err := Seal(0x17, packet, s.traffic.clientKey, s.traffic.clientIV, s.outgoing)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.outgoing++
	s.mu.Unlock()
	return writeAll(s.conn, record, time.Now().Add(s.timeout))
}

// ReceiveApplication receives and decrypts one long-link packet.
func (s *Session) ReceiveApplication() (Longlink, error) {
	return s.ReceiveApplicationUntil(time.Now().Add(s.timeout))
}

// ReceiveApplicationUntil receives and decrypts one long-link packet before
// deadline. ErrDeadlineExceeded means no complete packet arrived in time.
// Partial MMTLS records and partial long-link packets are retained across
// calls, so a short poll deadline never desynchronizes the stream. Concurrent
// calls are serialized.
func (s *Session) ReceiveApplicationUntil(deadline time.Time) (Longlink, error) {
	s.receiveMu.Lock()
	defer s.receiveMu.Unlock()
	for {
		if s.application != nil {
			packet, ok, err := s.application.NextPacket()
			if err != nil {
				return Longlink{}, err
			}
			if ok {
				return packet, nil
			}
		}
		if len(s.pending) >= 5 {
			header := [5]byte{}
			copy(header[:], s.pending[:5])
			if header[0] < 0x15 || header[0] > 0x19 || binary.BigEndian.Uint16(header[1:3]) != Version {
				return Longlink{}, errors.New("unexpected MMTLS header")
			}
			length := int(binary.BigEndian.Uint16(header[3:5]))
			if len(s.pending) >= 5+length {
				body := append([]byte(nil), s.pending[5:5+length]...)
				s.pending = s.pending[5+length:]
				if header[0] == 0x15 {
					return Longlink{}, errors.New("server returned MMTLS alert")
				}
				if header[0] != 0x17 {
					return Longlink{}, errors.New("expected application record")
				}
				s.mu.Lock()
				if s.closed {
					s.mu.Unlock()
					return Longlink{}, ErrConnectionClosed
				}
				plain, err := Open(Record{Header: header, Body: body}, s.traffic.serverKey, s.traffic.serverIV, s.incoming)
				if err == nil {
					s.incoming++
				}
				s.mu.Unlock()
				if err != nil {
					return Longlink{}, err
				}
				if s.application == nil {
					return UnpackLonglink(plain)
				}
				if err := s.application.Feed(plain); err != nil {
					return Longlink{}, err
				}
				continue
			}
		}
		if err := s.conn.SetReadDeadline(deadline); err != nil {
			return Longlink{}, err
		}
		buf := make([]byte, 4096)
		count, err := s.conn.Read(buf)
		if count > 0 {
			if len(s.pending)+count > limits.MaxMessageBytes+65540 {
				return Longlink{}, errors.New("MMTLS pending limit")
			}
			s.pending = append(s.pending, buf[:count]...)
		}
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				return Longlink{}, ErrDeadlineExceeded
			}
			if errors.Is(err, io.EOF) {
				return Longlink{}, ErrConnectionClosed
			}
			return Longlink{}, err
		}
		if count == 0 {
			return Longlink{}, ErrConnectionClosed
		}
	}
}

func readRecord(conn net.Conn, deadline time.Time, received *int, budget int) (Record, error) {
	var header [5]byte
	if err := readExact(conn, header[:], deadline); err != nil {
		return Record{}, err
	}
	if header[0] < 0x15 || header[0] > 0x19 || binary.BigEndian.Uint16(header[1:3]) != Version {
		return Record{}, errors.New("unexpected MMTLS header")
	}
	n := int(binary.BigEndian.Uint16(header[3:5]))
	*received += n + 5
	if *received > budget {
		return Record{}, errors.New("MMTLS receive budget exceeded")
	}
	body := make([]byte, n)
	if err := readExact(conn, body, deadline); err != nil {
		return Record{}, err
	}
	if header[0] == 0x15 {
		return Record{}, errors.New("server returned MMTLS alert")
	}
	return Record{Header: header, Body: body}, nil
}

func readExact(conn net.Conn, buf []byte, deadline time.Time) error {
	for len(buf) > 0 {
		if err := conn.SetReadDeadline(deadline); err != nil {
			return err
		}
		n, err := conn.Read(buf)
		if n > 0 {
			buf = buf[n:]
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return ErrConnectionClosed
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return ErrDeadlineExceeded
			}
			return err
		}
		if n == 0 {
			return ErrConnectionClosed
		}
	}
	return nil
}

func writeAll(conn net.Conn, buf []byte, deadline time.Time) error {
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	for len(buf) > 0 {
		n, err := conn.Write(buf)
		if n > 0 {
			buf = buf[n:]
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return ErrDeadlineExceeded
			}
			return err
		}
		if n == 0 {
			return ErrConnectionClosed
		}
	}
	return nil
}

func uint16Bytes(v uint16) []byte {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	return b[:]
}

func uint16LeBytes(v uint16) []byte {
	var b [2]byte
	binary.LittleEndian.PutUint16(b[:], v)
	return b[:]
}

func uint32Bytes(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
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

func unixTime() uint32 {
	return uint32(time.Now().Unix())
}
