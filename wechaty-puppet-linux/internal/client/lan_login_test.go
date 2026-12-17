package client

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestLANChallengeListenerQueuesUntilArmed(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := newLANChallengeFromListener(ln, []netip.Addr{netip.MustParseAddr("127.0.0.1")}, time.Now().Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer ch.stop()

	if ch.status() != "waiting_for_phone" {
		t.Fatalf("initial status = %q", ch.status())
	}

	// Connect before Arm — server must wait until armed and then send the frame.
	conn, err := net.DialTimeout("tcp4", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if err := ch.arm([]byte("lan-secret-token")); err != nil {
		t.Fatalf("arm: %v", err)
	}
	// Second arm must fail cleanly with already_armed.
	if err := ch.arm([]byte("other")); err == nil {
		t.Fatal("expected already_armed error")
	} else if reason, ok := LANLoginErrorReason(err); !ok || reason != "already_armed" {
		t.Fatalf("reason = %q, %v", reason, ok)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	if len(raw) < 4 || int(binary.BigEndian.Uint32(raw[:4])) != len(raw) {
		t.Fatalf("invalid frame len %d", len(raw))
	}
	var payload map[string]string
	if err := json.Unmarshal(raw[4:], &payload); err != nil {
		t.Fatal(err)
	}
	if payload["scene"] != "xwechat" || payload["token"] != "lan-secret-token" {
		t.Fatalf("payload = %+v", payload)
	}

	// Wait briefly for sent flag to be observable.
	deadline := time.Now().Add(time.Second)
	for ch.status() != "token_sent" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ch.status() != "token_sent" {
		t.Fatalf("status after delivery = %q", ch.status())
	}
}
