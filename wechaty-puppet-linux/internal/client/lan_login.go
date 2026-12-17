package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/nativecrypto"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/protocol/wire"
)

const (
	lanPortStart = 8050
	lanPortEnd   = 8100
)

// LANError carries a fixed snake_case reason when a LAN risk challenge fails.
type LANError struct {
	Reason string
}

func (e *LANError) Error() string {
	return fmt.Sprintf("LAN login challenge failed (%s)", e.Reason)
}

// LANLoginErrorReason returns the fixed failure reason when err is a *LANError.
func LANLoginErrorReason(err error) (string, bool) {
	var le *LANError
	if errors.As(err, &le) {
		return le.Reason, true
	}
	return "", false
}

// lanChallenge is a temporary, attempt-scoped local TCP listener replying with
// the authenticated LAN challenge token so the phone can verify LAN proximity.
type lanChallenge struct {
	addresses []netip.Addr
	port      uint16
	listener  net.Listener
	deadline  time.Time

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
	sent     uint32

	armMu   sync.Mutex
	armed   bool
	tokenCh chan []byte
}

func newLANChallenge(deadline time.Time) (*lanChallenge, error) {
	if !time.Now().Before(deadline) {
		return nil, &LANError{Reason: "cancelled_or_expired"}
	}
	addrs, err := localIPv4Addresses()
	if err != nil {
		return nil, &LANError{Reason: "interface_enumeration_failed"}
	}
	if len(addrs) == 0 {
		return nil, &LANError{Reason: "no_ipv4_address"}
	}
	ln, err := bindLANPort(lanPortStart, lanPortEnd)
	if err != nil {
		return nil, err
	}
	return newLANChallengeFromListener(ln, addrs, deadline)
}

func newLANChallengeFromListener(ln net.Listener, addrs []netip.Addr, deadline time.Time) (*lanChallenge, error) {
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 || tcpAddr.Port > 65535 {
		_ = ln.Close()
		return nil, &LANError{Reason: "listener_unavailable"}
	}
	c := &lanChallenge{
		addresses: append([]netip.Addr(nil), addrs...),
		port:      uint16(tcpAddr.Port),
		listener:  ln,
		deadline:  deadline,
		stopCh:    make(chan struct{}),
		doneCh:    make(chan struct{}),
		tokenCh:   make(chan []byte, 1),
	}
	go c.serve()
	return c, nil
}

func (c *lanChallenge) serve() {
	defer close(c.doneCh)
	defer func() { _ = c.listener.Close() }()

	// Keep connections queued until Arm supplies the authenticated token.
	timer := time.NewTimer(time.Until(c.deadline))
	defer timer.Stop()

	var frame []byte
	select {
	case <-c.stopCh:
		return
	case <-timer.C:
		return
	case frame = <-c.tokenCh:
	}
	defer func() {
		for i := range frame {
			frame[i] = 0
		}
	}()

	tcpLn, isTCP := c.listener.(*net.TCPListener)
	for {
		select {
		case <-c.stopCh:
			return
		default:
		}
		if !time.Now().Before(c.deadline) {
			return
		}
		if isTCP {
			_ = tcpLn.SetDeadline(time.Now().Add(50 * time.Millisecond))
		}
		conn, err := c.listener.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		writeDeadline := time.Now().Add(time.Second)
		if c.deadline.Before(writeDeadline) {
			writeDeadline = c.deadline
		}
		_ = conn.SetWriteDeadline(writeDeadline)
		if _, err := conn.Write(frame); err == nil {
			atomic.StoreUint32(&c.sent, 1)
		}
		_ = conn.Close()
	}
}

func (c *lanChallenge) request(device *DeviceProfile, identifier []byte) ([]byte, error) {
	randSlice, err := nativecrypto.RandomBytes(16)
	if err != nil {
		return nil, &LANError{Reason: "upload_failed"}
	}
	var random [16]byte
	copy(random[:], randSlice)
	return wire.LANUploadRequest(device, identifier, c.addresses, c.port, random)
}

func (c *lanChallenge) arm(token []byte) error {
	if !c.active() {
		return &LANError{Reason: "cancelled_or_expired"}
	}
	frame, err := wire.EncodeLANReplyFrame(token)
	if err != nil {
		return &LANError{Reason: "invalid_token"}
	}
	c.armMu.Lock()
	if c.armed {
		c.armMu.Unlock()
		for i := range frame {
			frame[i] = 0
		}
		return &LANError{Reason: "already_armed"}
	}
	c.armed = true
	c.armMu.Unlock()

	select {
	case c.tokenCh <- frame:
		return nil
	default:
		for i := range frame {
			frame[i] = 0
		}
		return &LANError{Reason: "listener_unavailable"}
	}
}

func (c *lanChallenge) active() bool {
	if c == nil || !time.Now().Before(c.deadline) {
		return false
	}
	select {
	case <-c.stopCh:
		return false
	case <-c.doneCh:
		return false
	default:
		return true
	}
}

func (c *lanChallenge) status() string {
	if !c.active() {
		return "stopped"
	}
	if atomic.LoadUint32(&c.sent) != 0 {
		return "token_sent"
	}
	return "waiting_for_phone"
}

func (c *lanChallenge) stop() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		close(c.stopCh)
		_ = c.listener.Close()
	})
	<-c.doneCh
}

func bindLANPort(start, end uint16) (net.Listener, error) {
	for port := start; port <= end; port++ {
		ln, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
		if err == nil {
			return ln, nil
		}
	}
	return nil, &LANError{Reason: "ports_unavailable"}
}

func localIPv4Addresses() ([]netip.Addr, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	seen := make(map[netip.Addr]struct{})
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || v4.IsUnspecified() {
				continue
			}
			addr, ok := netip.AddrFromSlice(v4)
			if !ok {
				continue
			}
			if _, dup := seen[addr]; dup {
				continue
			}
			seen[addr] = struct{}{}
			out = append(out, addr)
			if len(out) >= 64 {
				return out, nil
			}
		}
	}
	return out, nil
}

func (c *LoginClient) startLANLogin(ctx context.Context, attempt *LoginAttempt) error {
	if attempt.lanChallenge != nil {
		return nil
	}
	if attempt.lanUploadAttempted {
		return &LANError{Reason: "already_attempted"}
	}
	attempt.lanUploadAttempted = true
	deadline := time.Unix(int64(attempt.CreatedAt)+900, 0)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	ch, err := newLANChallenge(deadline)
	if err != nil {
		return err
	}
	req, err := ch.request(&attempt.Device, attempt.Identifier)
	if err != nil {
		ch.stop()
		return err
	}
	reply, cookie, _, err := c.prelogin(
		ctx,
		attempt.LongHost,
		attempt.ShortHost,
		wire.LANUploadCGI,
		wire.LANUploadPath,
		req,
		attempt.Cookie,
		nil,
		attempt.KeyVersion,
	)
	if err != nil {
		ch.stop()
		return &LANError{Reason: "upload_failed"}
	}
	if len(cookie) > 0 && len(cookie) <= 15 {
		attempt.Cookie = append([]byte(nil), cookie...)
	}
	token, err := wire.DecodeLANUploadResponse(reply)
	if err != nil {
		ch.stop()
		return &LANError{Reason: "invalid_token"}
	}
	defer func() {
		for i := range token {
			token[i] = 0
		}
	}()
	if err := ch.arm(token); err != nil {
		ch.stop()
		return err
	}
	attempt.lanChallenge = ch
	return nil
}
