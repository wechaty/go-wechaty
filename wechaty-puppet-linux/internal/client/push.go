package client

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/business"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/mmtls"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const (
	pushHeartbeatCGI      uint16 = 518
	pushHeartbeatCommand  uint32 = 238
	pushReplyOffset       uint32 = 1_000_000_000
	pushNoopCommand       uint32 = 6
	pushNoopSequence      uint32 = ^uint32(0)
	pushKeepaliveInterval        = 30 * time.Second
	pushWaitSlice                = time.Second
	pushMaxPackets               = 64
	pushMaxInbox                 = 8
)

// PushNotification is one decoded long-link notification.
type PushNotification struct {
	Command  uint32
	Selector uint32
}

type pushTransport interface {
	SendApplication(command, sequence uint32, payload []byte) error
	ReceiveApplicationUntil(deadline time.Time) (mmtls.Longlink, error)
	Close() error
}

type pushOpener func(ctx context.Context, host string, opts mmtls.Options) (pushTransport, error)

// PushConnection owns one persistent notification transport. Account RPC stays
// on the short link; notifications are used as sync wake-ups.
type PushConnection struct {
	mu     sync.Mutex
	pollMu sync.Mutex

	state     AccountState
	host      string
	opts      mmtls.Options
	opener    pushOpener
	timeout   time.Duration
	handshake func(context.Context) error
	cursor    func(context.Context) ([]byte, error)
	cookie    func() []byte
	onCookie  func([]byte)

	transport     pushTransport
	sequence      uint32
	lastKeepalive time.Time
	nextHeartbeat time.Time
	inbox         []PushNotification
	closed        bool
}

func newPushConnection(state *AccountState, host string, opts mmtls.Options, opener pushOpener) *PushConnection {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &PushConnection{
		state:   *cloneAccountState(state),
		host:    host,
		opts:    opts,
		opener:  opener,
		timeout: timeout,
	}
}

// Poll waits for one notification. A context deadline without a notification
// returns ok=false and no error. Further account requests are rejected after
// Close or Logout.
func (p *PushConnection) Poll(ctx context.Context) (PushNotification, bool, error) {
	p.pollMu.Lock()
	defer p.pollMu.Unlock()
	if err := p.ensureTransport(ctx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, mmtls.ErrDeadlineExceeded) {
			return PushNotification{}, false, nil
		}
		return PushNotification{}, false, err
	}
	if notification, ok := p.popInbox(); ok {
		return notification, true, nil
	}
	deadline, hasDeadline := ctx.Deadline()
	for {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return PushNotification{}, false, nil
			}
			return PushNotification{}, false, err
		}
		if hasDeadline && !time.Now().Before(deadline) {
			return PushNotification{}, false, nil
		}
		if p.heartbeatDue() {
			if err := p.heartbeat(ctx); err != nil {
				p.fail()
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, mmtls.ErrDeadlineExceeded) {
					return PushNotification{}, false, nil
				}
				return PushNotification{}, false, err
			}
			if notification, ok := p.popInbox(); ok {
				return notification, true, nil
			}
		}
		if err := p.Keepalive(ctx); err != nil {
			p.fail()
			return PushNotification{}, false, err
		}
		slice := time.Now().Add(pushWaitSlice)
		if hasDeadline && deadline.Before(slice) {
			slice = deadline
		}
		transport, ok := p.activeTransport()
		if !ok {
			return PushNotification{}, false, ErrAccountStopped
		}
		packet, err := transport.ReceiveApplicationUntil(slice)
		if errors.Is(err, mmtls.ErrDeadlineExceeded) {
			continue
		}
		if err != nil {
			p.fail()
			return PushNotification{}, false, err
		}
		if err := p.observe(packet); err != nil {
			p.fail()
			return PushNotification{}, false, err
		}
		if notification, ok := p.popInbox(); ok {
			return notification, true, nil
		}
	}
}

// Close stops the notification transport and zeroes its credential clone.
func (p *PushConnection) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	transport := p.transport
	p.transport = nil
	p.inbox = nil
	p.state.Zero()
	p.state = AccountState{}
	p.mu.Unlock()
	if transport != nil {
		_ = transport.Close()
	}
	return nil
}

func (p *PushConnection) ensureTransport(ctx context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrAccountStopped
	}
	if p.transport != nil {
		p.mu.Unlock()
		return nil
	}
	opener := p.opener
	host := p.host
	opts := p.opts
	p.mu.Unlock()
	if opener == nil {
		return errors.New("push opener is not configured")
	}
	transport, err := opener(ctx, host, opts)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = transport.Close()
		return ErrAccountStopped
	}
	p.transport = transport
	p.sequence = 1
	p.lastKeepalive = time.Now()
	p.nextHeartbeat = time.Time{}
	p.inbox = nil
	p.mu.Unlock()
	handshake := p.handshake
	if handshake == nil {
		handshake = p.heartbeat
	}
	if err := handshake(ctx); err != nil {
		p.fail()
		return err
	}
	return nil
}

func (p *PushConnection) heartbeat(ctx context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrAccountStopped
	}
	transport := p.transport
	if transport == nil {
		p.mu.Unlock()
		return errors.New("push transport unavailable")
	}
	sequence := p.sequence
	if sequence == 0 || sequence == pushNoopSequence {
		p.mu.Unlock()
		return errors.New("push sequence exhausted")
	}
	p.sequence++
	state := cloneAccountState(&p.state)
	p.mu.Unlock()
	defer state.Zero()

	var cursor []byte
	if p.cursor != nil {
		value, err := p.cursor(ctx)
		if err != nil {
			return err
		}
		cursor = value
	}
	request, err := wire.HeartbeatRequest(&state.Device, state.UIN, cursor)
	if err != nil {
		return err
	}
	cookie := state.Cookie
	if p.cookie != nil {
		cookie = p.cookie()
	}
	packet, err := business.PrepareAuthenticated(business.AuthState{
		ClientVersion: state.Device.ClientVersion,
		UIN:           state.UIN,
		Cookie:        cookie,
		SessionKey:    state.SessionKey,
		RequestKey:    state.RequestKey,
		ResponseKey:   state.ResponseKey,
	}, pushHeartbeatCGI, request)
	if err != nil {
		return err
	}
	defer packet.Zero()
	p.mu.Lock()
	if p.closed || p.transport != transport {
		p.mu.Unlock()
		return ErrAccountStopped
	}
	p.mu.Unlock()
	if err := transport.SendApplication(pushHeartbeatCommand, sequence, packet.Packet); err != nil {
		return err
	}
	deadline := time.Now().Add(p.timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	for i := 0; i < pushMaxPackets; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return mmtls.ErrDeadlineExceeded
		}
		slice := time.Now().Add(pushWaitSlice)
		if deadline.Before(slice) {
			slice = deadline
		}
		reply, err := transport.ReceiveApplicationUntil(slice)
		if errors.Is(err, mmtls.ErrDeadlineExceeded) {
			if !time.Now().Before(deadline) {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if reply.Sequence == sequence {
			if reply.Command != pushHeartbeatCommand+pushReplyOffset {
				return errors.New("unexpected heartbeat reply command")
			}
			plain, cookie, err := packet.DecodeVerifiedTransportReply(reply.Payload)
			if err != nil {
				return err
			}
			if len(cookie) != 0 {
				if len(cookie) > 15 {
					return errors.New("invalid auth cookie")
				}
				p.mu.Lock()
				if p.closed {
					p.mu.Unlock()
					return ErrAccountStopped
				}
				p.state.Cookie = append([]byte(nil), cookie...)
				p.mu.Unlock()
				if p.onCookie != nil {
					p.onCookie(append([]byte(nil), cookie...))
				}
			}
			heartbeat, err := wire.DecodeHeartbeat(plain)
			if err != nil {
				return err
			}
			interval := time.Duration(heartbeat.NextInterval) * time.Second
			if interval < pushKeepaliveInterval {
				interval = pushKeepaliveInterval
			}
			if interval > 180*time.Second {
				interval = 180 * time.Second
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return ErrAccountStopped
			}
			p.nextHeartbeat = time.Now().Add(interval)
			p.mu.Unlock()
			if heartbeat.Selector&7 != 0 {
				return p.queueNotification(PushNotification{
					Command:  pushHeartbeatCommand,
					Selector: heartbeat.Selector,
				})
			}
			return nil
		}
		if err := p.observe(reply); err != nil {
			return err
		}
	}
	return errors.New("push packet limit")
}

// Keepalive sends a NOOP when the connection has been idle long enough. It is
// safe to call between sync pages while Poll is not running; replies are
// consumed by the next Poll.
func (p *PushConnection) Keepalive(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrAccountStopped
	}
	now := time.Now()
	if now.Sub(p.lastKeepalive) < pushKeepaliveInterval {
		p.mu.Unlock()
		return nil
	}
	transport := p.transport
	p.lastKeepalive = now
	p.mu.Unlock()
	if transport == nil {
		return nil
	}
	p.mu.Lock()
	if p.closed || p.transport != transport {
		p.mu.Unlock()
		return ErrAccountStopped
	}
	p.mu.Unlock()
	return transport.SendApplication(pushNoopCommand, pushNoopSequence, nil)
}

func (p *PushConnection) observe(packet mmtls.Longlink) error {
	if packet.Command == pushNoopCommand+pushReplyOffset && packet.Sequence == pushNoopSequence {
		if len(packet.Payload) != 0 {
			return errors.New("invalid keepalive reply")
		}
		return nil
	}
	notification, ok, err := wire.DecodePushNotification(packet.Command, packet.Sequence, packet.Payload)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return p.queueNotification(PushNotification{
		Command:  notification.Command,
		Selector: notification.Selector,
	})
}

func (p *PushConnection) queueNotification(notification PushNotification) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrAccountStopped
	}
	for i := range p.inbox {
		if p.inbox[i].Command == notification.Command {
			p.inbox[i].Selector |= notification.Selector
			return nil
		}
	}
	if len(p.inbox) >= pushMaxInbox {
		return errors.New("push inbox limit")
	}
	p.inbox = append(p.inbox, notification)
	return nil
}

func (p *PushConnection) heartbeatDue() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.nextHeartbeat.IsZero() && !time.Now().Before(p.nextHeartbeat)
}

func (p *PushConnection) popInbox() (PushNotification, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.inbox) == 0 {
		return PushNotification{}, false
	}
	notification := p.inbox[0]
	p.inbox = p.inbox[1:]
	return notification, true
}

func (p *PushConnection) activeTransport() (pushTransport, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.transport == nil {
		return nil, false
	}
	return p.transport, true
}

func (p *PushConnection) fail() {
	p.mu.Lock()
	transport := p.transport
	p.transport = nil
	p.inbox = nil
	p.mu.Unlock()
	if transport != nil {
		_ = transport.Close()
	}
}
