package client

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/mmtls"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

type pushSend struct {
	command  uint32
	sequence uint32
	payload  []byte
}

type fakePushTransport struct {
	mu      sync.Mutex
	sends   []pushSend
	packets []mmtls.Longlink
	closed  bool
}

func (f *fakePushTransport) SendApplication(command, sequence uint32, payload []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, pushSend{
		command:  command,
		sequence: sequence,
		payload:  append([]byte(nil), payload...),
	})
	return nil
}

func (f *fakePushTransport) ReceiveApplicationUntil(deadline time.Time) (mmtls.Longlink, error) {
	f.mu.Lock()
	if len(f.packets) != 0 {
		packet := f.packets[0]
		f.packets = f.packets[1:]
		f.mu.Unlock()
		return packet, nil
	}
	f.mu.Unlock()
	wait := time.Until(deadline)
	if wait > 10*time.Millisecond {
		wait = 10 * time.Millisecond
	}
	if wait > 0 {
		time.Sleep(wait)
	}
	return mmtls.Longlink{}, mmtls.ErrDeadlineExceeded
}

func (f *fakePushTransport) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakePushTransport) queue(packet mmtls.Longlink) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.packets = append(f.packets, packet)
}

func (f *fakePushTransport) lastSend(t *testing.T) pushSend {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) == 0 {
		t.Fatal("no push send recorded")
	}
	return f.sends[len(f.sends)-1]
}

func newTestPushConnection(t *testing.T, transport pushTransport) *PushConnection {
	t.Helper()
	state := testAccountState(t)
	connection := newPushConnection(state, state.LongHost, mmtls.Options{Timeout: time.Second}, nil)
	connection.transport = transport
	connection.handshake = func(context.Context) error { return nil }
	connection.lastKeepalive = time.Now()
	return connection
}

func TestPushConnectionNotifications(t *testing.T) {
	transport := &fakePushTransport{}
	connection := newTestPushConnection(t, transport)
	defer func() { _ = connection.Close() }()

	selector := make([]byte, 4)
	binary.BigEndian.PutUint32(selector, 5)
	transport.queue(mmtls.Longlink{Command: wire.PushCommandSelector, Sequence: 0, Payload: selector})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	notification, ok, err := connection.Poll(ctx)
	if err != nil || !ok || notification.Command != wire.PushCommandSelector || notification.Selector != 5 {
		t.Fatalf("notification = %+v, %t, %v", notification, ok, err)
	}

	ctx, cancel = context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, ok, err := connection.Poll(ctx); err != nil || ok {
		t.Fatalf("timeout = %t, %v", ok, err)
	}
}

func TestPushConnectionCoalescesByCommand(t *testing.T) {
	transport := &fakePushTransport{}
	connection := newTestPushConnection(t, transport)
	defer func() { _ = connection.Close() }()
	first := make([]byte, 4)
	binary.BigEndian.PutUint32(first, 1)
	second := make([]byte, 4)
	binary.BigEndian.PutUint32(second, 3)
	if err := connection.observe(mmtls.Longlink{Command: wire.PushCommandSelector, Payload: first}); err != nil {
		t.Fatal(err)
	}
	if err := connection.observe(mmtls.Longlink{Command: wire.PushCommandSelector, Payload: second}); err != nil {
		t.Fatal(err)
	}
	notification, ok := connection.popInbox()
	if !ok || notification.Selector != 3 {
		t.Fatalf("coalesced = %+v, %t", notification, ok)
	}
}

func TestPushConnectionClosesAndRejects(t *testing.T) {
	transport := &fakePushTransport{}
	connection := newTestPushConnection(t, transport)
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	closed := transport.closed
	transport.mu.Unlock()
	if !closed {
		t.Fatal("transport not closed")
	}
	if _, _, err := connection.Poll(context.Background()); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("closed poll = %v", err)
	}
}

func TestPushConnectionCloseDuringPoll(t *testing.T) {
	transport := &fakePushTransport{}
	connection := newTestPushConnection(t, transport)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, _, err := connection.Poll(ctx)
		result <- err
	}()
	time.Sleep(20 * time.Millisecond)
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, ErrAccountStopped) {
			t.Fatalf("poll error = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("poll did not stop after close")
	}
}

func TestPushConnectionKeepalive(t *testing.T) {
	transport := &fakePushTransport{}
	connection := newTestPushConnection(t, transport)
	defer func() { _ = connection.Close() }()
	connection.mu.Lock()
	connection.lastKeepalive = time.Now().Add(-pushKeepaliveInterval)
	connection.mu.Unlock()
	if err := connection.Keepalive(context.Background()); err != nil {
		t.Fatal(err)
	}
	send := transport.lastSend(t)
	if send.command != pushNoopCommand || send.sequence != pushNoopSequence || len(send.payload) != 0 {
		t.Fatalf("keepalive send = %+v", send)
	}
}

func TestPushConnectionHeartbeatDeadline(t *testing.T) {
	state := testAccountState(t)
	transport := &fakePushTransport{}
	connection := newPushConnection(state, state.LongHost, mmtls.Options{Timeout: time.Second}, nil)
	connection.transport = transport
	connection.sequence = 1
	defer func() { _ = connection.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := connection.heartbeat(ctx)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, mmtls.ErrDeadlineExceeded) {
		t.Fatalf("heartbeat error = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("heartbeat took %v", elapsed)
	}
}

func TestPushConnectionHeartbeatSends(t *testing.T) {
	state := testAccountState(t)
	transport := &fakePushTransport{}
	connection := newPushConnection(state, state.LongHost, mmtls.Options{Timeout: 30 * time.Millisecond}, nil)
	connection.transport = transport
	connection.sequence = 1
	connection.lastKeepalive = time.Now()
	defer func() { _ = connection.Close() }()
	if err := connection.heartbeat(context.Background()); !errors.Is(err, mmtls.ErrDeadlineExceeded) {
		t.Fatalf("heartbeat error = %v", err)
	}
	send := transport.lastSend(t)
	if send.command != pushHeartbeatCommand || send.sequence != 1 || len(send.payload) == 0 {
		t.Fatalf("heartbeat send = %+v", send)
	}
}

func TestAccountClientPollPush(t *testing.T) {
	state := testAccountState(t)
	client, err := NewAccountClient(state, AccountOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Zero()
	transport := &fakePushTransport{}
	connection := newPushConnection(state, state.LongHost, mmtls.Options{Timeout: time.Second}, nil)
	connection.transport = transport
	connection.handshake = func(context.Context) error { return nil }
	connection.lastKeepalive = time.Now()
	client.push = connection

	selector := make([]byte, 4)
	binary.BigEndian.PutUint32(selector, 2)
	transport.queue(mmtls.Longlink{Command: wire.PushCommandSelector, Payload: selector})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	notification, ok, err := client.PollPush(ctx)
	if err != nil || !ok || notification.Selector != 2 {
		t.Fatalf("poll = %+v, %t, %v", notification, ok, err)
	}

	if err := client.KeepalivePush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	closed := transport.closed
	transport.mu.Unlock()
	if !closed {
		t.Fatal("push transport not closed with client")
	}
	if _, _, err := client.PollPush(context.Background()); !errors.Is(err, ErrAccountStopped) {
		t.Fatalf("stopped poll = %v", err)
	}
}
