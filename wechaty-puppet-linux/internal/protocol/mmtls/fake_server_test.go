package mmtls

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/limits"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
)

type fakeUpstream struct {
	listener net.Listener
	http     *httptest.Server
	pin      Pin
	signKey  *ecdsa.PrivateKey

	mu    sync.Mutex
	short *ShortSession
	reply func([]byte) ([]byte, error)
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	signKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&signKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin{
		Version:  5,
		ECDSAPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := &fakeUpstream{
		listener: listener,
		pin:      pin,
		signKey:  signKey,
		reply: func([]byte) ([]byte, error) {
			return []byte("synthetic short reply"), nil
		},
	}
	u.http = httptest.NewServer(http.HandlerFunc(u.handleShort))
	t.Cleanup(func() {
		_ = listener.Close()
		u.http.Close()
	})
	go u.accept()
	return u
}

func (u *fakeUpstream) accept() {
	for {
		conn, err := u.listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if err := u.serveHandshake(conn); err != nil {
				// The test observes the client-side failure; do not call
				// t.FailNow from this goroutine.
				return
			}
		}()
	}
}

func (u *fakeUpstream) dialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", u.listener.Addr().String())
}

func (u *fakeUpstream) httpClient() *http.Client {
	addr := u.http.Listener.Addr().String()
	return &http.Client{Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
		DisableKeepAlives: true,
	}}
}

func (u *fakeUpstream) setShort(s *ShortSession) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.short = s
}

func (u *fakeUpstream) getShort() *ShortSession {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.short
}

func readFrame(conn net.Conn) (Record, error) {
	var header [5]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return Record{}, err
	}
	if header[0] < 0x15 || header[0] > 0x19 || binary.BigEndian.Uint16(header[1:3]) != Version {
		return Record{}, errors.New("bad frame header")
	}
	body := make([]byte, int(binary.BigEndian.Uint16(header[3:5])))
	if _, err := io.ReadFull(conn, body); err != nil {
		return Record{}, err
	}
	return Record{Header: header, Body: body}, nil
}

func parseClientHello(body []byte) (map[uint32][]byte, error) {
	top := NewCursor(body)
	inner, err := top.Sized(4)
	if err != nil {
		return nil, err
	}
	if err := top.End(); err != nil {
		return nil, err
	}
	c := NewCursor(inner)
	if v, err := c.Uint(1); err != nil || v != 1 {
		return nil, errors.New("bad client hello")
	}
	versionLE, err := c.Take(2)
	if err != nil || binary.LittleEndian.Uint16(versionLE) != Version {
		return nil, errors.New("bad client hello version")
	}
	if v, err := c.Uint(1); err != nil || v != 1 {
		return nil, errors.New("bad client hello")
	}
	if v, err := c.Uint(2); err != nil || v != 0xc02b {
		return nil, errors.New("bad client hello cipher")
	}
	if _, err := c.Take(32); err != nil {
		return nil, err
	}
	if _, err := c.Take(4); err != nil {
		return nil, err
	}
	extSection, err := c.Sized(4)
	if err != nil {
		return nil, err
	}
	if err := c.End(); err != nil {
		return nil, err
	}
	e := NewCursor(extSection)
	if v, err := e.Uint(1); err != nil || v != 1 {
		return nil, errors.New("bad client extension count")
	}
	extension, err := e.Sized(4)
	if err != nil {
		return nil, err
	}
	if err := e.End(); err != nil {
		return nil, err
	}
	x := NewCursor(extension)
	if kind, err := x.Uint(2); err != nil || kind != 0x10 {
		return nil, errors.New("bad client key extension")
	}
	count, err := x.Uint(1)
	if err != nil || count != 2 {
		return nil, errors.New("bad client key count")
	}
	shares := make(map[uint32][]byte)
	for i := uint64(0); i < count; i++ {
		raw, err := x.Sized(4)
		if err != nil {
			return nil, err
		}
		s := NewCursor(raw)
		id, err := s.Uint(4)
		if err != nil {
			return nil, err
		}
		point, err := s.Sized(2)
		if err != nil {
			return nil, err
		}
		if err := s.End(); err != nil {
			return nil, err
		}
		shares[uint32(id)] = append([]byte(nil), point...)
	}
	return shares, nil
}

func (u *fakeUpstream) serveHandshake(conn net.Conn) error {
	clientRecord, err := readFrame(conn)
	if err != nil {
		return err
	}
	if clientRecord.Header[0] != 0x16 {
		return errors.New("expected client hello")
	}
	clientHello := clientRecord.Body
	shares, err := parseClientHello(clientHello)
	if err != nil {
		return err
	}
	clientPoint := shares[5]
	if clientPoint == nil {
		return errors.New("missing key 5")
	}
	serverKey, err := nativecrypto.GenerateP256()
	if err != nil {
		return err
	}
	shared, err := serverKey.Derive(clientPoint)
	if err != nil {
		return err
	}
	secret, err := handshakeSecret(shared)
	if err != nil {
		return err
	}
	serverHello, err := buildServerHello(5, serverKey.Public(), 1, 5)
	if err != nil {
		return err
	}
	transcript := append(append([]byte(nil), clientHello...), serverHello...)
	handshake, err := expandTraffic(secret, "handshake key expansion", transcript)
	if err != nil {
		return err
	}
	if _, err := conn.Write(mustFrame(0x16, serverHello)); err != nil {
		return err
	}
	signature, err := ecdsa.SignASN1(rand.Reader, u.signKey, nativecrypto.SHA256(nativecrypto.SHA256(transcript)))
	if err != nil {
		return err
	}
	signaturePlain := Section(append([]byte{0x0f}, sizedTest(signature)...))
	signatureRecord, err := Seal(0x16, signaturePlain, handshake.serverKey, handshake.serverIV, 1)
	if err != nil {
		return err
	}
	if _, err := conn.Write(signatureRecord); err != nil {
		return err
	}
	transcript = append(transcript, signaturePlain...)
	ticket := Ticket{
		Kind:     1,
		Lifetime: 600,
		Reserved: 0,
		Nonce:    bytes.Repeat([]byte{0x24}, 12),
		Opaque:   bytes.Repeat([]byte{0x17}, 32),
	}
	ticketBody, err := encodeTickets(ticket)
	if err != nil {
		return err
	}
	ticketRecord, err := Seal(0x16, ticketBody, handshake.serverKey, handshake.serverIV, 2)
	if err != nil {
		return err
	}
	if _, err := conn.Write(ticketRecord); err != nil {
		return err
	}
	accessPSK, err := nativecrypto.Expand(
		secret,
		append([]byte("PSK_ACCESS"), nativecrypto.SHA256(transcript)...),
		32,
	)
	if err != nil {
		return err
	}
	transcript = append(transcript, ticketBody...)
	finishedKey, err := nativecrypto.Expand(secret, []byte("server finished"), 32)
	if err != nil {
		return err
	}
	finished := nativecrypto.HMAC(finishedKey, nativecrypto.SHA256(transcript))
	finishedPlain := Section(append([]byte{0x14}, sizedTest(finished)...))
	finishedRecord, err := Seal(0x16, finishedPlain, handshake.serverKey, handshake.serverIV, 3)
	if err != nil {
		return err
	}
	if _, err := conn.Write(finishedRecord); err != nil {
		return err
	}

	clientFinishedRecord, err := readFrame(conn)
	if err != nil {
		return err
	}
	if clientFinishedRecord.Header[0] != 0x16 {
		return errors.New("expected client finished")
	}
	clientFinishedPlain, err := Open(clientFinishedRecord, handshake.clientKey, handshake.clientIV, 1)
	if err != nil {
		return err
	}
	clientFinished, err := signedPayload(clientFinishedPlain, 0x14)
	if err != nil {
		return err
	}
	expectedKey, err := nativecrypto.Expand(secret, []byte("client finished"), 32)
	if err != nil {
		return err
	}
	if !hmac.Equal(clientFinished, nativecrypto.HMAC(expectedKey, nativecrypto.SHA256(transcript))) {
		return errors.New("client finished mismatch")
	}
	expanded, err := nativecrypto.Expand(
		secret,
		append([]byte("expanded secret"), nativecrypto.SHA256(transcript)...),
		32,
	)
	if err != nil {
		return err
	}
	application, err := expandTraffic(expanded, "application data key expansion", transcript)
	if err != nil {
		return err
	}
	noopRecord, err := readFrame(conn)
	if err != nil {
		return err
	}
	if noopRecord.Header[0] != 0x17 {
		return errors.New("expected noop")
	}
	noopPlain, err := Open(noopRecord, application.clientKey, application.clientIV, 2)
	if err != nil {
		return err
	}
	noop, err := UnpackLonglink(noopPlain)
	if err != nil {
		return err
	}
	if noop.Command != 6 || noop.Sequence != ^uint32(0) || len(noop.Payload) != 0 {
		return errors.New("unexpected noop")
	}
	u.setShort(&ShortSession{AccessPSK: accessPSK, Ticket: ticket})
	reply, err := PackLonglink(0x3b9aca06, ^uint32(0), nil)
	if err != nil {
		return err
	}
	replyRecord, err := Seal(0x17, reply, application.serverKey, application.serverIV, 4)
	if err != nil {
		return err
	}
	if _, err := conn.Write(replyRecord); err != nil {
		return err
	}
	appRecord, err := readFrame(conn)
	if err != nil {
		return nil
	}
	if appRecord.Header[0] != 0x17 {
		return errors.New("expected application record")
	}
	appPlain, err := Open(appRecord, application.clientKey, application.clientIV, 3)
	if err != nil {
		return err
	}
	packet, err := UnpackLonglink(appPlain)
	if err != nil {
		return err
	}
	if packet.Command == 200 {
		first, err := PackLonglink(201, 1, []byte("merged-one"))
		if err != nil {
			return err
		}
		second, err := PackLonglink(202, 2, []byte("merged-two"))
		if err != nil {
			return err
		}
		merged, err := Seal(0x17, append(first, second...), application.serverKey, application.serverIV, 5)
		if err != nil {
			return err
		}
		split, err := PackLonglink(203, 3, []byte("split-packet"))
		if err != nil {
			return err
		}
		half := len(split) / 2
		firstRecord, err := Seal(0x17, split[:half], application.serverKey, application.serverIV, 6)
		if err != nil {
			return err
		}
		secondRecord, err := Seal(0x17, split[half:], application.serverKey, application.serverIV, 7)
		if err != nil {
			return err
		}
		for _, record := range [][]byte{merged, firstRecord, secondRecord} {
			if _, err := conn.Write(record); err != nil {
				return err
			}
		}
		return nil
	}
	echo, err := PackLonglink(packet.Command+1, packet.Sequence, packet.Payload)
	if err != nil {
		return err
	}
	echoRecord, err := Seal(0x17, echo, application.serverKey, application.serverIV, 5)
	if err != nil {
		return err
	}
	if _, err := conn.Write(echoRecord); err != nil {
		return err
	}
	return nil
}

func buildServerHello(keyID uint32, point []byte, region, version uint32) ([]byte, error) {
	pointSized, err := sized(point)
	if err != nil {
		return nil, err
	}
	extShare := Section(append(append(uint16Bytes(0x11), uint32Bytes(keyID)...), pointSized...))
	extCert := Section(append(append(uint16Bytes(0x13), uint32Bytes(region)...), uint32Bytes(version)...))
	extBlock := append([]byte{2}, append(extShare, extCert...)...)
	randomHello, err := nativecrypto.RandomBytes(32)
	if err != nil {
		return nil, err
	}
	body := append([]byte{2}, uint16LeBytes(Version)...)
	body = append(body, uint16Bytes(0xc02b)...)
	body = append(body, randomHello...)
	body = append(body, Section(extBlock)...)
	return Section(body), nil
}

func encodeTickets(tickets ...Ticket) ([]byte, error) {
	body := []byte{4, byte(len(tickets))}
	for _, ticket := range tickets {
		empty, err := sized(nil)
		if err != nil {
			return nil, err
		}
		nonce, err := sized(ticket.Nonce)
		if err != nil {
			return nil, err
		}
		opaque, err := sized(ticket.Opaque)
		if err != nil {
			return nil, err
		}
		t := append([]byte{ticket.Kind}, uint32Bytes(ticket.Lifetime)...)
		t = append(t, empty...)
		t = append(t, uint32Bytes(ticket.Reserved)...)
		t = append(t, nonce...)
		t = append(t, opaque...)
		body = append(body, Section(t)...)
	}
	return Section(body), nil
}

func mustFrame(kind byte, body []byte) []byte {
	f, err := Frame(kind, body)
	if err != nil {
		panic(err)
	}
	return f
}

func sizedTest(b []byte) []byte {
	out, err := sized(b)
	if err != nil {
		panic(err)
	}
	return out
}

func (u *fakeUpstream) handleShort(w http.ResponseWriter, r *http.Request) {
	short := u.getShort()
	if short == nil {
		http.Error(w, "no short session", http.StatusInternalServerError)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limits.MaxMessageBytes+1))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	records, err := parseRecords(body)
	if err != nil || len(records) < 4 {
		http.Error(w, "bad short request", http.StatusBadRequest)
		return
	}
	if records[0].Header[0] != 0x19 || records[1].Header[0] != 0x19 || records[len(records)-1].Header[0] != 0x15 {
		http.Error(w, "bad short sequence", http.StatusBadRequest)
		return
	}
	hello := records[0].Body
	earlyKeys, err := nativecrypto.Expand(
		short.AccessPSK,
		append([]byte("early data key expansion"), nativecrypto.SHA256(hello)...),
		28,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	extensions, err := Open(records[1], earlyKeys[:16], earlyKeys[16:], 1)
	if err != nil {
		http.Error(w, "bad early extensions", http.StatusBadRequest)
		return
	}
	var route []byte
	for i, record := range records[2 : len(records)-1] {
		chunk, err := Open(record, earlyKeys[:16], earlyKeys[16:], uint64(i)+2)
		if err != nil {
			http.Error(w, "bad early data", http.StatusBadRequest)
			return
		}
		route = append(route, chunk...)
	}
	routeTop := NewCursor(route)
	routeBody, err := routeTop.Sized(4)
	if err != nil {
		http.Error(w, "bad route", http.StatusBadRequest)
		return
	}
	rc := NewCursor(routeBody)
	path, err := rc.Sized(2)
	if err != nil {
		http.Error(w, "bad route path", http.StatusBadRequest)
		return
	}
	if _, err := rc.Sized(2); err != nil {
		http.Error(w, "bad route host", http.StatusBadRequest)
		return
	}
	payload, err := rc.Sized(4)
	if err != nil {
		http.Error(w, "bad route payload", http.StatusBadRequest)
		return
	}
	if err := rc.End(); err != nil {
		http.Error(w, "trailing route bytes", http.StatusBadRequest)
		return
	}
	closePlain, err := Open(records[len(records)-1], earlyKeys[:16], earlyKeys[16:], uint64(len(records))-1)
	if err != nil || !bytes.Equal(closePlain, Section([]byte{0, 1, 1})) {
		http.Error(w, "bad close", http.StatusBadRequest)
		return
	}
	_ = path

	reply, err := u.reply(payload)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	serverHello := buildShortServerHello()
	transcript := append(append(append([]byte(nil), hello...), extensions...), serverHello...)
	keys, err := nativecrypto.Expand(
		short.AccessPSK,
		append([]byte("handshake key expansion"), nativecrypto.SHA256(transcript)...),
		28,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	finishedKey, err := nativecrypto.Expand(short.AccessPSK, []byte("server finished"), 32)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	finished := nativecrypto.HMAC(finishedKey, nativecrypto.SHA256(transcript))
	finishedPlain := Section(append([]byte{0x14}, sizedTest(finished)...))
	finishedRecord, err := Seal(0x16, finishedPlain, keys[:16], keys[16:], 1)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := append(mustFrame(0x16, serverHello), finishedRecord...)
	var sequence uint64 = 2
	for len(reply) > 0 {
		n := len(reply)
		if n > limits.MaxRecordPlaintext {
			n = limits.MaxRecordPlaintext
		}
		record, err := Seal(0x17, reply[:n], keys[:16], keys[16:], sequence)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out = append(out, record...)
		reply = reply[n:]
		sequence++
	}
	closeRecord, err := Seal(0x15, Section([]byte{0, 1, 1}), keys[:16], keys[16:], sequence)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out = append(out, closeRecord...)
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(out)
}

func buildShortServerHello() []byte {
	randomHello := make([]byte, 32)
	_, _ = rand.Read(randomHello)
	body := append([]byte{2}, uint16LeBytes(Version)...)
	body = append(body, uint16Bytes(0xa8)...)
	body = append(body, randomHello...)
	body = append(body, Section([]byte{0})...)
	return Section(body)
}

func TestConnectAndShortExchange(t *testing.T) {
	u := newFakeUpstream(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := Connect(ctx, "long.weixin.qq.com", Options{
		Pins:        []Pin{u.pin},
		DialContext: u.dialContext,
		Timeout:     5 * time.Second,
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = session.Close() }()
	if session.CertRegion != 1 || session.CertVersion != 5 {
		t.Fatalf("certificate = %d/%d", session.CertRegion, session.CertVersion)
	}
	if len(session.Short.AccessPSK) != 32 || len(session.Short.Ticket.Opaque) == 0 {
		t.Fatalf("short session = %+v", session.Short)
	}
	reply, err := ShortExchange(ctx, &session.Short, "short.weixin.qq.com", "/cgi-bin/micromsg-bin/getloginqrcode", []byte("synthetic request"), Options{
		HTTPClient: u.httpClient(),
		Timeout:    5 * time.Second,
	})
	if err != nil {
		t.Fatalf("short exchange: %v", err)
	}
	if string(reply) != "synthetic short reply" {
		t.Fatalf("reply = %q", reply)
	}
}

func TestApplicationEcho(t *testing.T) {
	u := newFakeUpstream(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := Connect(ctx, "long.weixin.qq.com", Options{
		Pins:        []Pin{u.pin},
		DialContext: u.dialContext,
		Timeout:     5 * time.Second,
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = session.Close() }()
	payload := []byte("synthetic application payload")
	if err := session.SendApplication(100, 7, payload); err != nil {
		t.Fatalf("send: %v", err)
	}
	reply, err := session.ReceiveApplication()
	if err != nil {
		t.Fatalf("receive: %v", err)
	}
	if reply.Command != 101 || reply.Sequence != 7 || !bytes.Equal(reply.Payload, payload) {
		t.Fatalf("reply = %+v", reply)
	}
}

func TestApplicationReceiveDeadline(t *testing.T) {
	u := newFakeUpstream(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := Connect(ctx, "long.weixin.qq.com", Options{
		Pins:        []Pin{u.pin},
		DialContext: u.dialContext,
		Timeout:     5 * time.Second,
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = session.Close() }()
	if _, err := session.ReceiveApplicationUntil(time.Now().Add(10 * time.Millisecond)); !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("deadline error = %v", err)
	}
}

func TestApplicationRecordReassembly(t *testing.T) {
	u := newFakeUpstream(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := Connect(ctx, "long.weixin.qq.com", Options{
		Pins:        []Pin{u.pin},
		DialContext: u.dialContext,
		Timeout:     5 * time.Second,
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = session.Close() }()
	if err := session.SendApplication(200, 9, nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	want := []struct {
		command uint32
		payload string
	}{
		{201, "merged-one"},
		{202, "merged-two"},
		{203, "split-packet"},
	}
	for _, expected := range want {
		packet, err := session.ReceiveApplication()
		if err != nil {
			t.Fatalf("receive %d: %v", expected.command, err)
		}
		if packet.Command != expected.command || string(packet.Payload) != expected.payload {
			t.Fatalf("packet = %+v, want %d/%q", packet, expected.command, expected.payload)
		}
	}
}

func TestNewLonglinkDecoder(t *testing.T) {
	d := NewLonglinkDecoder()
	packet, err := PackLonglink(42, 9, []byte("synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Feed(packet); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.NextPacket()
	if err != nil || !ok {
		t.Fatalf("packet = %+v, %v, %v", got, ok, err)
	}
	if got.Command != 42 || got.Sequence != 9 || string(got.Payload) != "synthetic" {
		t.Fatalf("packet = %+v", got)
	}
}

func TestConnectRejectsUnknownPin(t *testing.T) {
	u := newFakeUpstream(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := Connect(ctx, "long.weixin.qq.com", Options{
		Pins:        []Pin{{Version: 1000, ECDSAPEM: u.pin.ECDSAPEM}},
		DialContext: u.dialContext,
		Timeout:     2 * time.Second,
	})
	if !errors.Is(err, ErrUnsupportedPin) {
		t.Fatalf("err = %v, want ErrUnsupportedPin", err)
	}
}

func TestShortExchangeLargeReply(t *testing.T) {
	u := newFakeUpstream(t)
	large := bytes.Repeat([]byte{0x5a}, 200000)
	u.mu.Lock()
	u.reply = func([]byte) ([]byte, error) { return large, nil }
	u.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := Connect(ctx, "long.weixin.qq.com", Options{
		Pins:        []Pin{u.pin},
		DialContext: u.dialContext,
		Timeout:     5 * time.Second,
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = session.Close() }()
	reply, err := ShortExchange(ctx, &session.Short, "short.weixin.qq.com", "/cgi-bin/micromsg-bin/getloginqrcode", []byte("req"), Options{
		HTTPClient: u.httpClient(),
		Timeout:    5 * time.Second,
	})
	if err != nil {
		t.Fatalf("short exchange: %v", err)
	}
	if !bytes.Equal(reply, large) {
		t.Fatalf("large reply mismatch: %d vs %d", len(reply), len(large))
	}
}
