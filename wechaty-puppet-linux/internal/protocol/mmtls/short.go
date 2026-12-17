package mmtls

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
)

// ValidateShortRoute accepts only ordinary CGI paths and the one exact
// underscore-bearing route used by call application authentication.
func ValidateShortRoute(path string) error {
	ordinary := strings.HasPrefix(path, "/cgi-bin/micromsg-bin/")
	if ordinary {
		for i := 0; i < len(path); i++ {
			c := path[i]
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '/' && c != '-' {
				ordinary = false
				break
			}
		}
	}
	if ordinary || path == "/cgi-bin/micromsg-bin/mm_ilink_cloud_app_auth" {
		return nil
	}
	return ErrUnsupportedRoute
}

func earlyHello(ticket Ticket) (hello, extensions []byte, err error) {
	if len(ticket.Nonce) != 12 || len(ticket.Opaque) == 0 {
		return nil, nil, errors.New("invalid short ticket")
	}
	now := unixTime()
	empty, err := sized(nil)
	if err != nil {
		return nil, nil, err
	}
	nonce, err := sized(ticket.Nonce)
	if err != nil {
		return nil, nil, err
	}
	opaque, err := sized(ticket.Opaque)
	if err != nil {
		return nil, nil, err
	}
	encoded := concat(
		[]byte{ticket.Kind},
		uint32Bytes(ticket.Lifetime),
		empty,
		uint32Bytes(ticket.Reserved),
		nonce,
		opaque,
	)
	ext := Section(concat(uint16Bytes(0x0f), []byte{1}, Section(encoded)))
	randomHello, err := nativecrypto.RandomBytes(32)
	if err != nil {
		return nil, nil, err
	}
	hello = Section(concat(
		[]byte{1},
		uint16LeBytes(Version),
		[]byte{1},
		uint16Bytes(0xa8),
		randomHello,
		uint32Bytes(now),
		Section(append([]byte{1}, ext...)),
	))
	extensions = Section(concat(
		[]byte{8},
		Section(concat(
			[]byte{1},
			Section(concat(uint16Bytes(0x12), uint32Bytes(now))),
		)),
	))
	return hello, extensions, nil
}

func prepareShortExchange(session ShortSession, host, path string, payload []byte) (hello, extensions, wire []byte, err error) {
	if err := ValidateHost(host); err != nil {
		return nil, nil, nil, err
	}
	if err := ValidateShortRoute(path); err != nil {
		return nil, nil, nil, err
	}
	if len(payload) > limits.MaxMessageBytes {
		return nil, nil, nil, errors.New("payload too large")
	}
	hello, extensions, err = earlyHello(session.Ticket)
	if err != nil {
		return nil, nil, nil, err
	}
	keys, err := nativecrypto.Expand(
		session.AccessPSK,
		append([]byte("early data key expansion"), nativecrypto.SHA256(hello)...),
		28,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	pathSized, err := sized([]byte(path))
	if err != nil {
		return nil, nil, nil, err
	}
	hostSized, err := sized([]byte(host))
	if err != nil {
		return nil, nil, nil, err
	}
	route := Section(concat(pathSized, hostSized, Section(payload)))
	helloRecord, err := Frame(0x19, hello)
	if err != nil {
		return nil, nil, nil, err
	}
	extensionRecord, err := Seal(0x19, extensions, keys[:16], keys[16:], 1)
	if err != nil {
		return nil, nil, nil, err
	}
	wire = append(wire, helloRecord...)
	wire = append(wire, extensionRecord...)
	var sequence uint64 = 2
	for len(route) > 0 {
		n := len(route)
		if n > limits.MaxRecordPlaintext {
			n = limits.MaxRecordPlaintext
		}
		record, err := Seal(0x17, route[:n], keys[:16], keys[16:], sequence)
		if err != nil {
			return nil, nil, nil, err
		}
		wire = append(wire, record...)
		route = route[n:]
		sequence++
	}
	closeRecord, err := Seal(0x15, Section([]byte{0, 1, 1}), keys[:16], keys[16:], sequence)
	if err != nil {
		return nil, nil, nil, err
	}
	wire = append(wire, closeRecord...)
	return hello, extensions, wire, nil
}

// ShortExchange sends one authenticated short-link request and returns its
// authenticated plaintext reply.
func ShortExchange(ctx context.Context, session *ShortSession, host, path string, payload []byte, opts Options) ([]byte, error) {
	opts, err := opts.normalized()
	if err != nil {
		return nil, err
	}
	hello, extensions, wire, err := prepareShortExchange(*session, host, path, payload)
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		transport := &http.Transport{
			Proxy:             nil,
			DialContext:       opts.DialContext,
			DisableKeepAlives: true,
		}
		client = &http.Client{Transport: transport, Timeout: opts.Timeout}
	} else {
		copyClient := *client
		client = &copyClient
		if client.Timeout == 0 {
			client.Timeout = opts.Timeout
		}
	}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	var route [4]byte
	if err := nativecrypto.FillRandom(route[:]); err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("http://%s/mmtls/%x", host, route[:])
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(wire))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", "MicroMessenger Client")
	req.Header.Set("Upgrade", "mmtls")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Connection", "close")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("native shortlink HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limits.MaxMessageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > limits.MaxMessageBytes {
		return nil, errors.New("shortlink receive budget exceeded")
	}
	return decodeShortReply(body, session, hello, extensions)
}

func parseRecords(input []byte) ([]Record, error) {
	c := NewCursor(input)
	var records []Record
	for c.offset < len(input) {
		headerBytes, err := c.Take(5)
		if err != nil {
			return nil, err
		}
		var header [5]byte
		copy(header[:], headerBytes)
		if header[0] < 0x15 || header[0] > 0x19 || binary.BigEndian.Uint16(header[1:3]) != Version {
			return nil, errors.New("invalid shortlink header")
		}
		n := int(binary.BigEndian.Uint16(header[3:5]))
		body, err := c.Take(n)
		if err != nil {
			return nil, err
		}
		records = append(records, Record{Header: header, Body: append([]byte(nil), body...)})
	}
	return records, nil
}

func decodeShortReply(input []byte, session *ShortSession, hello, extensions []byte) ([]byte, error) {
	records, err := parseRecords(input)
	if err != nil {
		return nil, err
	}
	if len(records) < 4 || records[0].Header[0] != 0x16 || records[1].Header[0] != 0x16 || records[len(records)-1].Header[0] != 0x15 {
		return nil, errors.New("invalid shortlink sequence")
	}
	for _, r := range records[2 : len(records)-1] {
		if r.Header[0] != 0x17 {
			return nil, errors.New("invalid shortlink sequence")
		}
	}
	top := NewCursor(records[0].Body)
	body, err := top.Sized(4)
	if err != nil {
		return nil, err
	}
	if err := top.End(); err != nil {
		return nil, err
	}
	b := NewCursor(body)
	if v, err := b.Uint(1); err != nil || v != 2 {
		return nil, errors.New("unsupported shortlink selection")
	}
	versionLe, err := b.Take(2)
	if err != nil || binary.LittleEndian.Uint16(versionLe) != Version {
		return nil, errors.New("unsupported shortlink selection")
	}
	if v, err := b.Uint(2); err != nil || v != 0xa8 {
		return nil, errors.New("unsupported shortlink selection")
	}
	if _, err := b.Take(32); err != nil {
		return nil, err
	}
	ext, err := b.Sized(4)
	if err != nil {
		return nil, err
	}
	if err := b.End(); err != nil {
		return nil, err
	}
	e := NewCursor(ext)
	count, err := e.Uint(1)
	if err != nil || count != 0 {
		return nil, errors.New("unsupported shortlink extensions")
	}
	if err := e.End(); err != nil {
		return nil, err
	}
	transcript := concat(hello, extensions, records[0].Body)
	keys, err := nativecrypto.Expand(
		session.AccessPSK,
		append([]byte("handshake key expansion"), nativecrypto.SHA256(transcript)...),
		28,
	)
	if err != nil {
		return nil, err
	}
	finishedPlain, err := Open(records[1], keys[:16], keys[16:], 1)
	if err != nil {
		return nil, err
	}
	finished, err := signedPayload(finishedPlain, 0x14)
	if err != nil {
		return nil, err
	}
	expectedKey, err := nativecrypto.Expand(session.AccessPSK, []byte("server finished"), 32)
	if err != nil {
		return nil, err
	}
	expected := nativecrypto.HMAC(expectedKey, nativecrypto.SHA256(transcript))
	if !hmac.Equal(finished, expected) {
		return nil, errors.New("shortlink Finished failed")
	}
	var plain []byte
	for i, r := range records[2 : len(records)-1] {
		chunk, err := Open(r, keys[:16], keys[16:], uint64(i)+2)
		if err != nil {
			return nil, err
		}
		plain = append(plain, chunk...)
		if len(plain) > limits.MaxMessageBytes {
			return nil, errors.New("shortlink plaintext too large")
		}
	}
	closePlain, err := Open(records[len(records)-1], keys[:16], keys[16:], uint64(len(records))-1)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(closePlain, Section([]byte{0, 1, 1})) {
		return nil, errors.New("unexpected shortlink close")
	}
	return plain, nil
}
