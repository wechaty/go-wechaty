package mmtls

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
)

func hexBytes(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestZeroPrefixedP256SecretAuthenticatesRecord(t *testing.T) {
	own, err := nativecrypto.FromPrivateP256([]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := nativecrypto.FromPrivateP256([]byte{1, 123})
	if err != nil {
		t.Fatal(err)
	}
	shared, err := own.Derive(peer.Public())
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(shared); got != "005543894af3d00ed7d740abdbd75c96b06877b787db5f70eea78b90a8d7c00a" {
		t.Fatalf("shared = %s", got)
	}
	secret, err := handshakeSecret(shared)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := expandTraffic(secret, "handshake key expansion", []byte("synthetic client hellosynthetic server hello"))
	if err != nil {
		t.Fatal(err)
	}
	wire := hexBytes(t, "16f10400314bbd4e0fa2f28903e143496cf3f42dd756b3e792e8359afb180b5bfaff820fcb03742b63ba60e98e9e3ac32f99f851f031")
	record := Record{Header: [5]byte{}, Body: wire[5:]}
	copy(record.Header[:], wire[:5])
	plain, err := Open(record, keys.serverKey, keys.serverIV, 1)
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != "synthetic server signature record" {
		t.Fatalf("plaintext = %q", plain)
	}
	if _, err := Open(record, keys.serverKey, keys.serverIV, 2); err == nil {
		t.Fatal("wrong sequence accepted")
	}
	tampered := Record{Header: record.Header, Body: append([]byte(nil), record.Body...)}
	tampered.Body[len(tampered.Body)-1] ^= 1
	if _, err := Open(tampered, keys.serverKey, keys.serverIV, 1); err == nil {
		t.Fatal("tampered record accepted")
	}
}

func TestHostValidation(t *testing.T) {
	for _, host := range []string{
		"long.weixin.qq.com",
		"short.weixin.qq.com",
		"cdn.wechat.com",
		"a-b.c.wechat.com",
	} {
		if err := ValidateHost(host); err != nil {
			t.Fatalf("valid host %q rejected: %v", host, err)
		}
	}
	for _, host := range []string{
		"",
		"weixin.qq.com",
		"Long.weixin.qq.com",
		"long.weixin.qq.com.evil.test",
		"-long.weixin.qq.com",
		"long..weixin.qq.com",
		"long.weixin.qq.com:80",
		"http://long.weixin.qq.com",
		"long.weixin.qq.com/x",
		"长.weixin.qq.com",
	} {
		if err := ValidateHost(host); !errors.Is(err, ErrUnsupportedHost) {
			t.Fatalf("invalid host %q err = %v", host, err)
		}
	}
}

func TestShortRouteValidation(t *testing.T) {
	for _, path := range []string{
		"/cgi-bin/micromsg-bin/heartbeat",
		"/cgi-bin/micromsg-bin/voipilinkack",
		"/cgi-bin/micromsg-bin/mm_ilink_cloud_app_auth",
	} {
		if err := ValidateShortRoute(path); err != nil {
			t.Fatalf("valid route %q rejected: %v", path, err)
		}
	}
	for _, path := range []string{
		"/cgi-bin/micromsg-bin/another_route",
		"/cgi-bin/micromsg-bin/mm_ilink_cloud_app_auth/extra",
		"/cgi-bin/micromsg-bin/mm_ilink_cloud_app_auth?x=1",
		"/cgi-bin/micromsg-bin/mm_ilink_cloud_app_auth#x",
		"/cgi-bin/micromsg-bin/mm_ilink_cloud_app_auth\r\nX: y",
		"/cgi-bin/micromsg-bin/mm_ilink_cloud_app_auth\x00",
		"/cgi-bin/micromsg-bin/%2e%2e",
		"/cgi-bin/micromsg-bin/../x",
		"/cgi-bin/micromsg-bin/\\x",
		"/cgi-bin/micromsg-bin/音",
		"http://example.test/cgi-bin/micromsg-bin/heartbeat",
	} {
		if err := ValidateShortRoute(path); !errors.Is(err, ErrUnsupportedRoute) {
			t.Fatalf("invalid route %q err = %v", path, err)
		}
	}
}

func TestPrepareShortExchangeSplitsRoute(t *testing.T) {
	session := ShortSession{
		AccessPSK: bytes.Repeat([]byte{0x42}, 32),
		Ticket: Ticket{
			Kind:     1,
			Lifetime: 3600,
			Reserved: 0,
			Nonce:    bytes.Repeat([]byte{0x24}, 12),
			Opaque:   bytes.Repeat([]byte{0x17}, 32),
		},
	}
	const (
		host = "short.weixin.qq.com"
		path = "/cgi-bin/micromsg-bin/mmemojiupload"
	)
	for _, size := range []int{0, 60000, 98400, 200000} {
		payload := bytes.Repeat([]byte{0xa5}, size)
		hello, extensions, wire, err := prepareShortExchange(session, host, path, payload)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := nativecrypto.Expand(
			session.AccessPSK,
			append([]byte("early data key expansion"), nativecrypto.SHA256(hello)...),
			28,
		)
		if err != nil {
			t.Fatal(err)
		}
		records, err := parseRecords(wire)
		if err != nil {
			t.Fatal(err)
		}
		if len(records) < 4 || records[0].Header[0] != 0x19 || !bytes.Equal(records[0].Body, hello) {
			t.Fatalf("size %d: bad hello record", size)
		}
		extPlain, err := Open(records[1], keys[:16], keys[16:], 1)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(extPlain, extensions) {
			t.Fatalf("size %d: extensions mismatch", size)
		}
		var route []byte
		for i, record := range records[2 : len(records)-1] {
			if record.Header[0] != 0x17 {
				t.Fatalf("size %d: data record kind %x", size, record.Header[0])
			}
			chunk, err := Open(record, keys[:16], keys[16:], uint64(i)+2)
			if err != nil {
				t.Fatal(err)
			}
			route = append(route, chunk...)
		}
		pathSized, _ := sized([]byte(path))
		hostSized, _ := sized([]byte(host))
		want := Section(append(append(pathSized, hostSized...), Section(payload)...))
		if !bytes.Equal(route, want) {
			t.Fatalf("size %d: route mismatch", size)
		}
		closePlain, err := Open(records[len(records)-1], keys[:16], keys[16:], uint64(len(records))-1)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(closePlain, Section([]byte{0, 1, 1})) {
			t.Fatalf("size %d: close mismatch", size)
		}
		if _, err := Open(records[len(records)-1], keys[:16], keys[16:], uint64(len(records))); err == nil {
			t.Fatalf("size %d: close accepted wrong sequence", size)
		}
		if size <= 60000 && len(records) != 4 {
			t.Fatalf("size %d: records = %d, want 4", size, len(records))
		}
		if size > 60000 && len(records) == 4 {
			t.Fatalf("size %d: unexpectedly single data record", size)
		}
	}
}

func TestLonglinkRoundTripAndDecoder(t *testing.T) {
	a, err := PackLonglink(24, 0, []byte{0, 0, 0, 6})
	if err != nil {
		t.Fatal(err)
	}
	b, err := PackLonglink(1000000238, 23, bytes.Repeat([]byte{2}, 256))
	if err != nil {
		t.Fatal(err)
	}
	both := append(append([]byte(nil), a...), b...)
	for cut := 0; cut < len(a); cut++ {
		d := &LonglinkDecoder{maxPayload: 16 << 20}
		if err := d.Feed(both[:cut]); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := d.NextPacket(); err != nil || ok {
			t.Fatalf("cut %d: unexpected packet (%v, %v)", cut, ok, err)
		}
		if err := d.Feed(both[cut:]); err != nil {
			t.Fatal(err)
		}
		first, ok, err := d.NextPacket()
		if err != nil || !ok || first.Command != 24 || first.Sequence != 0 {
			t.Fatalf("cut %d: first = %+v, %v, %v", cut, first, ok, err)
		}
		second, ok, err := d.NextPacket()
		if err != nil || !ok || second.Command != 1000000238 || second.Sequence != 23 {
			t.Fatalf("cut %d: second = %+v, %v, %v", cut, second, ok, err)
		}
		if _, ok, err := d.NextPacket(); err != nil || ok {
			t.Fatalf("cut %d: trailing packet", cut)
		}
	}
	for _, n := range []uint32{0, 15, uint32(16<<20) + 17, ^uint32(0)} {
		d := &LonglinkDecoder{maxPayload: 16 << 20}
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], n)
		if err := d.Feed(length[:]); err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.NextPacket(); err == nil {
			t.Fatalf("length %d accepted", n)
		}
	}
	invalid := append([]byte(nil), a...)
	invalid[7] = 2
	d := &LonglinkDecoder{maxPayload: 16 << 20}
	if err := d.Feed(invalid[:8]); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.NextPacket(); err == nil {
		t.Fatal("invalid envelope accepted")
	}
	if _, err := PackLonglink(1, 1, make([]byte, 65504)); err == nil {
		t.Fatal("oversized payload accepted")
	}
}
