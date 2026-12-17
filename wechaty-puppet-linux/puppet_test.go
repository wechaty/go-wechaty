package puppetlinux

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"
	"github.com/wechaty/go-wechaty/wechaty/user"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	wxprofile "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
)

func newTestSession() *fakeRuntime {
	return &fakeRuntime{ownUsername: "wxid_synthetic"}
}

type fakeLogin struct {
	started chan struct{}
	attempt driver.LoginAttempt
}

func (f *fakeLogin) Start(_ context.Context, _ string) (driver.LoginAttempt, error) {
	if f.started != nil {
		select {
		case <-f.started:
		default:
			close(f.started)
		}
	}
	if f.attempt != nil {
		return f.attempt, nil
	}
	return testAttemptForFake(), nil
}

type fakeAttempt struct {
	qr      []byte
	session driver.AccountSession
	onPoll  func(context.Context) (driver.LoginStatus, error)

	mu     sync.Mutex
	polls  int
	closed bool
}

func (a *fakeAttempt) Challenge() driver.LoginChallenge {
	return driver.LoginChallenge{
		QRCode:    append([]byte(nil), a.qr...),
		ExpiresAt: time.Now().Add(240 * time.Second),
	}
}

func (a *fakeAttempt) Poll(ctx context.Context) (driver.LoginStatus, error) {
	if a.onPoll != nil {
		return a.onPoll(ctx)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.polls++
	if a.polls == 1 {
		return driver.LoginScanned, nil
	}
	return driver.LoginApproved, nil
}

func (a *fakeAttempt) Complete(context.Context) (driver.AccountSession, error) {
	if a.session == nil {
		return nil, errors.New("synthetic login has no session")
	}
	return a.session, nil
}

func (a *fakeAttempt) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
}

func testAttemptForFake() *fakeAttempt {
	return &fakeAttempt{qr: []byte("synthetic png"), session: newTestSession()}
}

func TestWechatyQRCodeScanBridge(t *testing.T) {
	qrPNG := func() []byte {
		img := image.NewRGBA(image.Rect(0, 0, 21, 21))
		for x := 0; x < 21; x++ {
			for y := 0; y < 21; y++ {
				img.Set(x, y, color.RGBA{R: 1, G: 2, B: 3, A: 255})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}()
	attempt := testAttemptForFake()
	attempt.qr = qrPNG
	fake := &fakeLogin{started: make(chan struct{}), attempt: attempt}
	p, err := newWithDriver(Options{PollInterval: time.Millisecond, LoginTimeout: time.Second, DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	p.login = fake
	w := wechaty.NewWechaty(wechaty.WithPuppet(p))
	type scanEvent struct {
		qr     string
		status schemas.ScanStatus
	}
	scans := make(chan scanEvent, 8)
	w.OnScan(func(_ *wechaty.Context, qrCode string, status schemas.ScanStatus, _ string) {
		scans <- scanEvent{qr: qrCode, status: status}
	})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	sawQR := false
	for {
		select {
		case event := <-scans:
			if event.status == schemas.ScanStatusWaiting {
				const prefix = "data:image/png;base64,"
				if !strings.HasPrefix(event.qr, prefix) {
					t.Fatalf("scan QR is not a PNG data URI: %.40q", event.qr)
				}
				decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(event.qr, prefix))
				if err != nil || !bytes.Equal(decoded, qrPNG) {
					t.Fatalf("scan QR decode = %d bytes, %v", len(decoded), err)
				}
				if config, err := png.DecodeConfig(bytes.NewReader(decoded)); err != nil || config.Width != 21 || config.Height != 21 {
					t.Fatalf("scan QR image = %+v, %v", config, err)
				}
				sawQR = true
			}
			if event.status == schemas.ScanStatusConfirmed {
				if !sawQR {
					t.Fatal("go-wechaty confirmed before exposing a scannable QR")
				}
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("go-wechaty QR scan bridge timeout")
		}
	}
}

func TestStartWithAccountEmitsLoginAndReady(t *testing.T) {
	account := newTestSession()
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: account})
	if err != nil {
		t.Fatal(err)
	}
	var loginID string
	var ready bool
	p.On(schemas.PuppetEventNameLogin, func(i ...interface{}) {
		loginID = i[0].(*schemas.EventLoginPayload).ContactId
	})
	p.On(schemas.PuppetEventNameReady, func(i ...interface{}) {
		ready = true
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	if p.SelfID() != "wxid_synthetic" {
		t.Fatalf("self id = %q", p.SelfID())
	}
	if loginID != "wxid_synthetic" || !ready {
		t.Fatalf("login = %q, ready = %t", loginID, ready)
	}
	payload, err := p.ContactPayload("wxid_synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if payload.Name != "wxid_synthetic" || !payload.Friend {
		t.Fatalf("self payload = %+v", payload)
	}
	ids, err := p.ContactList()
	if err != nil || len(ids) != 1 || ids[0] != "wxid_synthetic" {
		t.Fatalf("contact list = %v, %v", ids, err)
	}
	if _, err := p.RoomList(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("room list error = %v", err)
	}
	account.contactResult = driver.ContactMutationReceipt{Accepted: true}
	if err := p.SetContactAlias("wxid_synthetic", "alias"); err != nil {
		t.Fatalf("alias error = %v", err)
	}
	p.Stop()
	if p.SelfID() != "" {
		t.Fatalf("self id after stop = %q", p.SelfID())
	}
}

func TestQRLoginEvents(t *testing.T) {
	fake := &fakeLogin{started: make(chan struct{})}
	p, err := newWithDriver(Options{PollInterval: time.Millisecond, LoginTimeout: time.Second, DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	p.login = fake
	scans := make(chan schemas.ScanStatus, 8)
	p.On(schemas.PuppetEventNameScan, func(i ...interface{}) {
		scans <- i[0].(*schemas.EventScanPayload).Status
	})
	loginCh := make(chan string, 1)
	p.On(schemas.PuppetEventNameLogin, func(i ...interface{}) {
		loginCh <- i[0].(*schemas.EventLoginPayload).ContactId
	})
	readyCh := make(chan struct{}, 1)
	p.On(schemas.PuppetEventNameReady, func(i ...interface{}) {
		readyCh <- struct{}{}
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	select {
	case <-readyCh:
	case <-time.After(2 * time.Second):
		t.Fatal("ready event timeout")
	}
	var got []schemas.ScanStatus
	for {
		select {
		case status := <-scans:
			got = append(got, status)
			if status == schemas.ScanStatusConfirmed {
				goto confirmed
			}
		case <-time.After(time.Second):
			t.Fatalf("scan events = %v", got)
		}
	}
confirmed:
	if len(got) != 3 || got[0] != schemas.ScanStatusWaiting || got[1] != schemas.ScanStatusScanned || got[2] != schemas.ScanStatusConfirmed {
		t.Fatalf("scan events = %v", got)
	}
	select {
	case id := <-loginCh:
		if id != "wxid_synthetic" {
			t.Fatalf("login id = %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("login event timeout")
	}
	if p.SelfID() != "wxid_synthetic" {
		t.Fatalf("self id = %q", p.SelfID())
	}
}

type blockingLogin struct {
	started chan struct{}
	once    sync.Once
}

func (b *blockingLogin) Start(_ context.Context, _ string) (driver.LoginAttempt, error) {
	b.once.Do(func() { close(b.started) })
	return &fakeAttempt{
		qr: []byte("synthetic png"),
		onPoll: func(ctx context.Context) (driver.LoginStatus, error) {
			<-ctx.Done()
			return driver.LoginPending, ctx.Err()
		},
	}, nil
}

func TestStopCancelsPendingLogin(t *testing.T) {
	p, err := newWithDriver(Options{PollInterval: time.Millisecond, LoginTimeout: time.Minute, DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	blocking := &blockingLogin{started: make(chan struct{})}
	p.login = blocking
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocking.started:
	case <-time.After(time.Second):
		t.Fatal("login did not start")
	}
	stopped := make(chan struct{})
	go func() {
		p.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not cancel login")
	}
}

func TestWechatyDingDongBridge(t *testing.T) {
	account := newTestSession()
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: account})
	if err != nil {
		t.Fatal(err)
	}
	w := wechaty.NewWechaty(wechaty.WithPuppet(p))
	dong := make(chan string, 1)
	w.OnDong(func(_ *wechaty.Context, data string) {
		dong <- data
	})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	p.Ding("synthetic dong")
	select {
	case data := <-dong:
		if data != "synthetic dong" {
			t.Fatalf("dong = %q", data)
		}
	case <-time.After(time.Second):
		t.Fatal("go-wechaty ding/dong timeout")
	}
}

func TestDingAndLogout(t *testing.T) {
	account := newTestSession()
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: account})
	if err != nil {
		t.Fatal(err)
	}
	dong := make(chan string, 1)
	p.On(schemas.PuppetEventNameDong, func(i ...interface{}) {
		dong <- i[0].(*schemas.EventDongPayload).Data
	})
	logout := make(chan string, 1)
	p.On(schemas.PuppetEventNameLogout, func(i ...interface{}) {
		logout <- i[0].(*schemas.EventLogoutPayload).ContactId
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	p.Ding("synthetic dong")
	select {
	case data := <-dong:
		if data != "synthetic dong" {
			t.Fatalf("dong = %q", data)
		}
	case <-time.After(time.Second):
		t.Fatal("ding timeout")
	}
	if err := p.Logout(); err != nil {
		t.Fatal(err)
	}
	if p.SelfID() != "" {
		t.Fatalf("self id after logout = %q", p.SelfID())
	}
	account.mu.Lock()
	calls := account.logoutCalls
	account.mu.Unlock()
	if calls != 1 {
		t.Fatalf("native logout calls = %d", calls)
	}
	select {
	case id := <-logout:
		if id != "wxid_synthetic" {
			t.Fatalf("logout id = %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("logout timeout")
	}
	p.Stop()
}

func TestLogoutClearsLocalStateOnNativeError(t *testing.T) {
	failure := errors.New("synthetic logout failure")
	account := newTestSession()
	account.logoutErr = failure
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: account})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	if err := p.Logout(); !errors.Is(err, failure) {
		t.Fatalf("logout error = %v", err)
	}
	if p.SelfID() != "" {
		t.Fatalf("self id after failed logout = %q", p.SelfID())
	}
	account.mu.Lock()
	calls, closed := account.logoutCalls, account.closed
	account.mu.Unlock()
	if calls != 1 {
		t.Fatalf("native logout calls = %d", calls)
	}
	if closed {
		t.Fatal("puppet closed a caller-owned session on logout")
	}
	p.Stop()
}

func TestLoginSessionIsClosedOnLogoutError(t *testing.T) {
	failure := errors.New("synthetic logout failure")
	session := newTestSession()
	session.logoutErr = failure
	attempt := &fakeAttempt{qr: []byte("synthetic png"), session: session}
	p, err := newWithDriver(Options{PollInterval: time.Millisecond, LoginTimeout: time.Second, DisableSync: true}, driverConfig{login: &fakeLogin{attempt: attempt}})
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 1)
	p.On(schemas.PuppetEventNameReady, func(...interface{}) { ready <- struct{}{} })
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("ready event timeout")
	}
	if err := p.Logout(); !errors.Is(err, failure) {
		t.Fatalf("logout error = %v", err)
	}
	session.mu.Lock()
	closed, calls := session.closed, session.logoutCalls
	session.mu.Unlock()
	if !closed {
		t.Fatal("login session was not closed after a failed logout")
	}
	if calls != 1 {
		t.Fatalf("native logout calls = %d", calls)
	}
}

func TestLoginSessionIsClosedOnLogout(t *testing.T) {
	session := newTestSession()
	attempt := &fakeAttempt{qr: []byte("synthetic png"), session: session}
	p, err := newWithDriver(Options{PollInterval: time.Millisecond, LoginTimeout: time.Second, DisableSync: true}, driverConfig{login: &fakeLogin{attempt: attempt}})
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 1)
	p.On(schemas.PuppetEventNameReady, func(...interface{}) { ready <- struct{}{} })
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("ready event timeout")
	}
	if err := p.Logout(); err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	closed, calls := session.closed, session.logoutCalls
	session.mu.Unlock()
	if !closed {
		t.Fatal("login session was not closed")
	}
	if calls != 1 {
		t.Fatalf("native logout calls = %d", calls)
	}
}

func TestRequireExternalLogin(t *testing.T) {
	p, err := newWithDriver(Options{}, driverConfig{requireExternalLogin: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err == nil {
		t.Fatal("start accepted without external login")
	}
}

func TestUnsupportedInterfaceMethods(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: newTestSession()})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	cases := []struct {
		name string
		call func() error
	}{
		{"MessageImage", func() error { _, err := p.MessageImage("id", schemas.ImageType(0)); return err }},
		{"ContactAlias", func() error { _, err := p.ContactAlias("id"); return err }},
		{"ContactQRCode", func() error { _, err := p.ContactQRCode("id"); return err }},
		{"SetContactAvatar", func() error { return p.SetContactAvatar("id", nil) }},
		{"ContactAvatar", func() error { _, err := p.ContactAvatar("id"); return err }},
		{"ContactRawPayloadOther", func() error { _, err := p.ContactRawPayload("other"); return err }},
		{"ContactPayloadOther", func() error { _, err := p.ContactPayload("other"); return err }},
		{"SetContactSelfName", func() error { return p.SetContactSelfName("name") }},
		{"ContactSelfQRCode", func() error { _, err := p.ContactSelfQRCode(); return err }},
		{"SetContactSelfSignature", func() error { return p.SetContactSelfSignature("sig") }},
		{"MessageSendMiniProgram", func() error { _, err := p.MessageSendMiniProgram("id", nil); return err }},
		{"MessageFile", func() error { _, err := p.MessageFile("id"); return err }},
		{"MessageLocation", func() error { _, err := p.MessageLocation("id"); return err }},
		{"MessageSendLocation", func() error { _, err := p.MessageSendLocation("id", nil); return err }},
		{"MessageRawPayload", func() error { _, err := p.MessageRawPayload("id"); return err }},
		{"MessagePayload", func() error { _, err := p.MessagePayload("id"); return err }},
		{"MessageSendContact", func() error { _, err := p.MessageSendContact("id", "contact"); return err }},
		{"MessageURL", func() error { _, err := p.MessageURL("id"); return err }},
		{"MessageRawMiniProgramPayload", func() error { _, err := p.MessageRawMiniProgramPayload("id"); return err }},
		{"RoomRawPayload", func() error { _, err := p.RoomRawPayload("id"); return err }},
		{"RoomPayload", func() error { _, err := p.RoomPayload("id"); return err }},
		{"RoomList", func() error { _, err := p.RoomList(); return err }},
		{"RoomAvatar", func() error { _, err := p.RoomAvatar("room"); return err }},
		{"RoomTopic", func() error { _, err := p.RoomTopic("room"); return err }},
		{"RoomQRCode", func() error { _, err := p.RoomQRCode("room"); return err }},
		{"RoomMemberList", func() error { _, err := p.RoomMemberList("room"); return err }},
		{"RoomMemberRawPayload", func() error { _, err := p.RoomMemberRawPayload("room", "contact"); return err }},
		{"RoomMemberPayload", func() error { _, err := p.RoomMemberPayload("room", "contact"); return err }},
		{"RoomMemberSearch", func() error { _, err := p.RoomMemberSearch("room", "query"); return err }},
		{"RoomAnnounce", func() error { _, err := p.RoomAnnounce("room"); return err }},
		{"RoomInvitationAccept", func() error { return p.RoomInvitationAccept("id") }},
		{"RoomInvitationRawPayload", func() error { _, err := p.RoomInvitationRawPayload("id"); return err }},
		{"RoomInvitationPayload", func() error { _, err := p.RoomInvitationPayload("id"); return err }},
		{"FriendshipSearchPhone", func() error { _, err := p.FriendshipSearchPhone("phone"); return err }},
		{"TagContactAdd", func() error { return p.TagContactAdd("tag", "contact") }},
		{"TagContactRemove", func() error { return p.TagContactRemove("tag", "contact") }},
		{"TagContactDelete", func() error { return p.TagContactDelete("tag") }},
		{"TagContactList", func() error { _, err := p.TagContactList("contact"); return err }},
	}
	for _, c := range cases {
		if err := c.call(); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%s error = %v, want ErrUnsupported", c.name, err)
		}
	}
}

type failingLogin struct{}

func (failingLogin) Start(context.Context, string) (driver.LoginAttempt, error) {
	return nil, errors.New("synthetic start failure")
}

func TestQRLoginErrorEvent(t *testing.T) {
	p, err := newWithDriver(Options{PollInterval: time.Millisecond, LoginTimeout: time.Second, DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	p.login = failingLogin{}
	errCh := make(chan string, 1)
	p.On(schemas.PuppetEventNameError, func(i ...interface{}) {
		errCh <- i[0].(*schemas.EventErrorPayload).Data
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case data := <-errCh:
		if !strings.Contains(data, "synthetic start failure") {
			t.Fatalf("error = %q", data)
		}
	case <-time.After(time.Second):
		t.Fatal("error event timeout")
	}
	p.Stop()
}

type pendingLogin struct{}

func (pendingLogin) Start(context.Context, string) (driver.LoginAttempt, error) {
	return &fakeAttempt{
		qr: []byte("synthetic png"),
		onPoll: func(context.Context) (driver.LoginStatus, error) {
			return driver.LoginPending, nil
		},
	}, nil
}

func TestQRLoginTimeoutAndOnQRCode(t *testing.T) {
	qrCh := make(chan []byte, 1)
	p, err := newWithDriver(Options{
		PollInterval: time.Millisecond,
		LoginTimeout: 20 * time.Millisecond,
		OnQRCode: func(png []byte) {
			qrCh <- append([]byte(nil), png...)
		},
	}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	p.login = pendingLogin{}
	scans := make(chan schemas.ScanStatus, 8)
	p.On(schemas.PuppetEventNameScan, func(i ...interface{}) {
		scans <- i[0].(*schemas.EventScanPayload).Status
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case png := <-qrCh:
		if string(png) != "synthetic png" {
			t.Fatalf("QR = %q", png)
		}
	case <-time.After(time.Second):
		t.Fatal("QR callback timeout")
	}
	sawTimeout := false
	for {
		select {
		case status := <-scans:
			if status == schemas.ScanStatusTimeout {
				sawTimeout = true
			}
		case <-time.After(time.Second):
			if !sawTimeout {
				t.Fatal("scan timeout not emitted")
			}
			p.Stop()
			return
		}
		if sawTimeout {
			p.Stop()
			return
		}
	}
}

func TestStopIdempotent(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: newTestSession()})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	p.Stop()
	p.Stop()
	if err := p.Logout(); err != nil {
		t.Fatal(err)
	}
}

func TestWechatyAccountLoginBridge(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: newTestSession()})
	if err != nil {
		t.Fatal(err)
	}
	w := wechaty.NewWechaty(wechaty.WithPuppet(p))
	loginCh := make(chan *user.ContactSelf, 1)
	readyCh := make(chan struct{}, 1)
	w.OnLogin(func(_ *wechaty.Context, contact *user.ContactSelf) {
		loginCh <- contact
	})
	w.OnReady(func(_ *wechaty.Context) {
		readyCh <- struct{}{}
	})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	select {
	case contact := <-loginCh:
		if contact.Id != "wxid_synthetic" {
			t.Fatalf("login contact = %q", contact.Id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wechaty login bridge timeout")
	}
	select {
	case <-readyCh:
	case <-time.After(2 * time.Second):
		t.Fatal("wechaty ready bridge timeout")
	}
}

func TestWechatyQRLoginBridge(t *testing.T) {
	fake := &fakeLogin{started: make(chan struct{})}
	p, err := newWithDriver(Options{PollInterval: time.Millisecond, LoginTimeout: time.Second, DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	p.login = fake
	w := wechaty.NewWechaty(wechaty.WithPuppet(p))
	scans := make(chan schemas.ScanStatus, 8)
	w.OnScan(func(_ *wechaty.Context, _ string, status schemas.ScanStatus, _ string) {
		scans <- status
	})
	loginCh := make(chan *user.ContactSelf, 1)
	w.OnLogin(func(_ *wechaty.Context, contact *user.ContactSelf) {
		loginCh <- contact
	})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	select {
	case contact := <-loginCh:
		if contact.Id != "wxid_synthetic" {
			t.Fatalf("login contact = %q", contact.Id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wechaty QR login bridge timeout")
	}
	var got []schemas.ScanStatus
	for {
		select {
		case status := <-scans:
			got = append(got, status)
			if status == schemas.ScanStatusConfirmed {
				goto confirmed
			}
		case <-time.After(time.Second):
			t.Fatalf("scan statuses = %v", got)
		}
	}
confirmed:
	if len(got) != 3 || got[0] != schemas.ScanStatusWaiting || got[1] != schemas.ScanStatusScanned || got[2] != schemas.ScanStatusConfirmed {
		t.Fatalf("scan statuses = %v", got)
	}
}

type fakeProfile struct {
	contacts     []wxprofile.Contact
	groups       []wxprofile.Group
	members      map[string][]wxprofile.GroupMember
	message      wxprofile.Message
	imageMessage *wxprofile.Message
	voiceMessage *wxprofile.Message
	fileMessage  *wxprofile.Message
	videoMessage *wxprofile.Message
	avatar       wxprofile.CachedBytes
	cachedImage  wxprofile.CachedImage
	cachedVoice  wxprofile.CachedBytes
	cachedFile   wxprofile.CachedBytes
	cachedVideo  wxprofile.CachedBytes
	imageErr     error
	mediaErr     error
	imageQuality wxprofile.ImageQuality
}

func (f *fakeProfile) Contacts(_ wxprofile.ListQuery) ([]wxprofile.Contact, error) {
	return append([]wxprofile.Contact(nil), f.contacts...), nil
}
func (f *fakeProfile) Contact(username string) (wxprofile.Contact, error) {
	for _, contact := range f.contacts {
		if contact.Username == username {
			return contact, nil
		}
	}
	return wxprofile.Contact{}, wxprofile.ErrNotCached
}
func (f *fakeProfile) Groups(_ wxprofile.ListQuery) ([]wxprofile.Group, error) {
	return append([]wxprofile.Group(nil), f.groups...), nil
}
func (f *fakeProfile) Group(username string) (wxprofile.Group, error) {
	for _, group := range f.groups {
		if group.Username == username {
			return group, nil
		}
	}
	return wxprofile.Group{}, wxprofile.ErrNotCached
}
func (f *fakeProfile) GroupMembers(room string, _ wxprofile.ListQuery) ([]wxprofile.GroupMember, error) {
	return append([]wxprofile.GroupMember(nil), f.members[room]...), nil
}
func (f *fakeProfile) Threads(wxprofile.ListQuery) ([]wxprofile.Thread, error) {
	return nil, nil
}

func (f *fakeProfile) Messages(_ wxprofile.MessageQuery) ([]wxprofile.Message, error) {
	messages := []wxprofile.Message{f.message}
	for _, message := range []*wxprofile.Message{f.imageMessage, f.voiceMessage, f.fileMessage, f.videoMessage} {
		if message != nil {
			messages = append(messages, *message)
		}
	}
	return messages, nil
}
func (f *fakeProfile) Avatar(username string) (wxprofile.CachedBytes, error) {
	if username == "alice" || username == "room@chatroom" {
		return f.avatar, nil
	}
	return wxprofile.CachedBytes{}, wxprofile.ErrNotCached
}

func (f *fakeProfile) CachedImage(id wxprofile.MessageID, quality wxprofile.ImageQuality) (wxprofile.CachedImage, error) {
	f.imageQuality = quality
	if f.imageErr != nil {
		return wxprofile.CachedImage{}, f.imageErr
	}
	if id == f.message.ID || (f.imageMessage != nil && id == f.imageMessage.ID) {
		return f.cachedImage, nil
	}
	return wxprofile.CachedImage{}, wxprofile.ErrNotCached
}

func (f *fakeProfile) CachedVoice(id wxprofile.MessageID) (wxprofile.CachedBytes, error) {
	if f.mediaErr != nil {
		return wxprofile.CachedBytes{}, f.mediaErr
	}
	if f.voiceMessage != nil && id == f.voiceMessage.ID {
		return f.cachedVoice, nil
	}
	return wxprofile.CachedBytes{}, wxprofile.ErrNotCached
}

func (f *fakeProfile) CachedFile(id wxprofile.MessageID) (wxprofile.CachedBytes, error) {
	if f.mediaErr != nil {
		return wxprofile.CachedBytes{}, f.mediaErr
	}
	if f.fileMessage != nil && id == f.fileMessage.ID {
		return f.cachedFile, nil
	}
	return wxprofile.CachedBytes{}, wxprofile.ErrNotCached
}

func (f *fakeProfile) CachedVideo(id wxprofile.MessageID) (wxprofile.CachedBytes, error) {
	if f.mediaErr != nil {
		return wxprofile.CachedBytes{}, f.mediaErr
	}
	if f.videoMessage != nil && id == f.videoMessage.ID {
		return f.cachedVideo, nil
	}
	return wxprofile.CachedBytes{}, wxprofile.ErrNotCached
}

func (f *fakeProfile) Message(id wxprofile.MessageID) (wxprofile.Message, error) {
	if id == f.message.ID {
		return f.message, nil
	}
	for _, message := range []*wxprofile.Message{f.imageMessage, f.voiceMessage, f.fileMessage, f.videoMessage} {
		if message != nil && id == message.ID {
			return *message, nil
		}
	}
	return wxprofile.Message{}, wxprofile.ErrNotCached
}

func newFakeProfile() *fakeProfile {
	remark := "Alice Remark"
	nick := "Alice Nick"
	alias := "alice_wx"
	localType := int64(3)
	owner := "wxid_test"
	topic := "Room Topic"
	announcement := "hello room"
	text := "hello from alice"
	sender := "alice"
	peer := "room@chatroom"
	alice := wxprofile.Contact{
		Username:  "alice",
		Label:     remark,
		Nickname:  &nick,
		Remark:    &remark,
		Alias:     &alias,
		LocalType: &localType,
	}
	self := wxprofile.Contact{Username: "wxid_test", Label: "Self"}
	roomDisplay := "Alice In Room"
	room := wxprofile.Group{
		Username:         "room@chatroom",
		Label:            topic,
		Owner:            &owner,
		AdministratorIDs: []string{"alice"},
		Announcement:     &announcement,
	}
	messageID := wxprofile.MessageID{Database: "message/message_0.db", Table: "Msg_00000000000000000000000000000001", LocalID: "1"}
	return &fakeProfile{
		contacts: []wxprofile.Contact{alice, self},
		groups:   []wxprofile.Group{room},
		members: map[string][]wxprofile.GroupMember{
			"room@chatroom": {
				{Username: "alice", Label: remark, RoomDisplayName: &roomDisplay, Contact: alice},
				{Username: "wxid_test", Label: "Self", Contact: self},
			},
		},
		avatar: wxprofile.CachedBytes{MediaType: "image/png", Bytes: []byte("avatar-bytes")},
		cachedImage: wxprofile.CachedImage{
			Media:   wxprofile.CachedBytes{MediaType: "image/png", Bytes: []byte("image-bytes")},
			Quality: wxprofile.VerifiedImageOriginal,
			Width:   8,
			Height:  8,
		},
		message: wxprofile.Message{
			ID:         messageID,
			Sender:     &sender,
			Peer:       &peer,
			Type:       1,
			CreateTime: 1000,
			Content:    wxprofile.DecodedField{Text: &text, State: wxprofile.DecodeUTF8},
		},
	}
}

func TestProfileBackedPuppet(t *testing.T) {
	profile := newFakeProfile()
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: newTestSession(), profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	ids, err := p.ContactList()
	if err != nil || len(ids) != 2 || ids[0] != "alice" || ids[1] != "wxid_test" {
		t.Fatalf("contacts = %v, %v", ids, err)
	}
	payload, err := p.ContactRawPayload("alice")
	if err != nil {
		t.Fatal(err)
	}
	if payload.Name != "Alice Nick" || payload.Alias != "Alice Remark" || payload.WeiXin != "alice_wx" || !payload.Friend {
		t.Fatalf("contact payload = %+v", payload)
	}
	if alias, err := p.ContactAlias("alice"); err != nil || alias != "Alice Remark" {
		t.Fatalf("alias = %q, %v", alias, err)
	}
	if _, err := p.ContactRawPayload("nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing contact error = %v", err)
	}
	found, err := p.ContactSearch(&schemas.ContactQueryFilter{Id: "alice"}, nil)
	if err != nil || len(found) != 1 || found[0] != "alice" {
		t.Fatalf("contact search = %v, %v", found, err)
	}

	rooms, err := p.RoomList()
	if err != nil || len(rooms) != 1 || rooms[0] != "room@chatroom" {
		t.Fatalf("rooms = %v, %v", rooms, err)
	}
	room, err := p.RoomRawPayload("room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if room.Topic != "Room Topic" || room.OwnerId != "wxid_test" || len(room.MemberIdList) != 2 ||
		len(room.AdminIdList) != 1 || room.AdminIdList[0] != "alice" {
		t.Fatalf("room = %+v", room)
	}
	if topic, err := p.RoomTopic("room@chatroom"); err != nil || topic != "Room Topic" {
		t.Fatalf("topic = %q, %v", topic, err)
	}
	if announcement, err := p.RoomAnnounce("room@chatroom"); err != nil || announcement != "hello room" {
		t.Fatalf("announcement = %q, %v", announcement, err)
	}
	members, err := p.RoomMemberList("room@chatroom")
	if err != nil || len(members) != 2 || members[0] != "alice" {
		t.Fatalf("members = %v, %v", members, err)
	}
	member, err := p.RoomMemberRawPayload("room@chatroom", "alice")
	if err != nil || member.Id != "alice" || member.RoomAlias != "Alice In Room" ||
		member.Name != "Alice Nick" {
		t.Fatalf("member = %+v, %v", member, err)
	}
	selfMember, err := p.RoomMemberRawPayload("room@chatroom", "wxid_test")
	if err != nil || selfMember.RoomAlias != "Self" {
		t.Fatalf("member without display = %+v, %v", selfMember, err)
	}
	if _, err := p.RoomMemberRawPayload("room@chatroom", "nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing member error = %v", err)
	}
	contactAvatar, err := p.ContactAvatar("alice")
	if err != nil {
		t.Fatal(err)
	}
	avatarBytes, err := contactAvatar.ToBytes()
	if err != nil || string(avatarBytes) != "avatar-bytes" {
		t.Fatalf("contact avatar = %q, %v", avatarBytes, err)
	}
	roomAvatar, err := p.RoomAvatar("room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if avatarBytes, err := roomAvatar.ToBytes(); err != nil || string(avatarBytes) != "avatar-bytes" {
		t.Fatalf("room avatar = %q, %v", avatarBytes, err)
	}
	if _, err := p.ContactAvatar("nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing avatar error = %v", err)
	}

	messageID := profile.message.ID.String()
	message, err := p.MessageRawPayload(messageID)
	if err != nil {
		t.Fatal(err)
	}
	if message.Text != "hello from alice" || message.Type != schemas.MessageTypeText {
		t.Fatalf("message = %+v", message)
	}
	if message.RoomId != "room@chatroom" || message.TalkerId != "alice" || message.ListenerId != "" {
		t.Fatalf("message routing = %+v", message.MessagePayloadRoom)
	}
	if _, err := p.MessageRawPayload("not-a-message"); err == nil {
		t.Fatal("bad message id accepted")
	}
	searched, err := p.MessageSearch(&schemas.MessageQueryFilter{RoomId: "room@chatroom", Text: "hello from alice"})
	if err != nil || len(searched) != 1 || searched[0] != messageID {
		t.Fatalf("message search = %v, %v", searched, err)
	}
	missingID := wxprofile.MessageID{Database: "message/message_0.db", Table: "Msg_00000000000000000000000000000001", LocalID: "2"}
	if _, err := p.MessageRawPayload(missingID.String()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing message error = %v", err)
	}
}

func TestProfileBackedMessageImage(t *testing.T) {
	profile := newFakeProfile()
	imageID := wxprofile.MessageID{
		Database: "message/message_0.db",
		Table:    "Msg_00000000000000000000000000000002",
		LocalID:  "9",
	}
	sender := "bob"
	peer := "bob"
	content := `<msg><img md5="0123456789abcdef0123456789abcdef"/></msg>`
	profile.imageMessage = &wxprofile.Message{
		ID:         imageID,
		Sender:     &sender,
		Peer:       &peer,
		Type:       3,
		CreateTime: 1001,
		Content:    wxprofile.DecodedField{Text: &content, State: wxprofile.DecodeUTF8},
	}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: newTestSession(), profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	cases := []struct {
		imageType schemas.ImageType
		quality   wxprofile.ImageQuality
	}{
		{schemas.ImageTypeUnknown, wxprofile.ImageQualityBest},
		{schemas.ImageTypeHD, wxprofile.ImageQualityBest},
		{schemas.ImageTypeThumbnail, wxprofile.ImageQualityThumbnail},
		{schemas.ImageTypeArtwork, wxprofile.ImageQualityOriginal},
	}
	for _, c := range cases {
		box, err := p.MessageImage(imageID.String(), c.imageType)
		if err != nil {
			t.Fatalf("image type %d: %v", c.imageType, err)
		}
		if profile.imageQuality != c.quality {
			t.Fatalf("image type %d quality = %d, want %d", c.imageType, profile.imageQuality, c.quality)
		}
		data, err := box.ToBytes()
		if err != nil || string(data) != "image-bytes" || box.Name != "image.png" {
			t.Fatalf("image type %d box = %q/%q, %v", c.imageType, box.Name, data, err)
		}
	}
	if _, err := p.MessageImage(imageID.String(), schemas.ImageType(9)); err == nil {
		t.Fatal("unknown image type accepted")
	}
	if _, err := p.MessageImage("not-a-message", schemas.ImageTypeHD); err == nil {
		t.Fatal("invalid message id accepted")
	}
	missing := wxprofile.MessageID{Database: imageID.Database, Table: imageID.Table, LocalID: "10"}
	if _, err := p.MessageImage(missing.String(), schemas.ImageTypeHD); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing image error = %v", err)
	}

	file, err := p.MessageFile(imageID.String())
	if err != nil {
		t.Fatal(err)
	}
	if data, err := file.ToBytes(); err != nil || string(data) != "image-bytes" || file.Name != "image.png" {
		t.Fatalf("message file = %q/%q, %v", file.Name, data, err)
	}
	if _, err := p.MessageFile(profile.message.ID.String()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("text message file error = %v", err)
	}

	profile.imageErr = wxprofile.ErrNotCached
	if _, err := p.MessageImage(imageID.String(), schemas.ImageTypeHD); !errors.Is(err, ErrNotFound) {
		t.Fatalf("profile error mapping = %v", err)
	}
	profile.imageErr = nil
	profile.cachedImage.Media = wxprofile.CachedBytes{MediaType: "image/jpeg", Bytes: []byte("jpeg-bytes")}
	jpeg, err := p.MessageImage(imageID.String(), schemas.ImageTypeHD)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := jpeg.ToBytes(); err != nil || string(data) != "jpeg-bytes" || jpeg.Name != "image.jpg" {
		t.Fatalf("jpeg box = %q/%q, %v", jpeg.Name, data, err)
	}
}

func TestProfileBackedMessageFileAttachments(t *testing.T) {
	profile := newFakeProfile()
	makeID := func(local string) wxprofile.MessageID {
		return wxprofile.MessageID{
			Database: "message/message_0.db",
			Table:    "Msg_" + strings.Repeat("0", 31) + local,
			LocalID:  local,
		}
	}
	fileID := makeID("6")
	videoID := makeID("7")
	voiceID := makeID("8")
	profile.fileMessage = &wxprofile.Message{ID: fileID, Type: 49}
	profile.videoMessage = &wxprofile.Message{ID: videoID, Type: 43}
	profile.voiceMessage = &wxprofile.Message{ID: voiceID, Type: 34}
	voiceLength := int64(2000)
	profile.cachedFile = wxprofile.CachedBytes{MediaType: "application/octet-stream", FileName: "report.txt", Bytes: []byte("file-bytes")}
	profile.cachedVideo = wxprofile.CachedBytes{MediaType: "application/octet-stream", Bytes: []byte("video-bytes")}
	profile.cachedVoice = wxprofile.CachedBytes{
		MediaType:         "application/octet-stream",
		Bytes:             []byte("voice-bytes"),
		VoiceLengthMillis: &voiceLength,
	}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: newTestSession(), profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()

	cases := []struct {
		id   wxprofile.MessageID
		name string
		data string
	}{
		{fileID, "report.txt", "file-bytes"},
		{videoID, "video.bin", "video-bytes"},
		{voiceID, "voice.sil", "voice-bytes"},
	}
	for _, c := range cases {
		box, err := p.MessageFile(c.id.String())
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		data, err := box.ToBytes()
		if err != nil || box.Name != c.name || string(data) != c.data {
			t.Fatalf("%s box = %q/%q, %v", c.name, box.Name, data, err)
		}
	}
	voiceBox, err := p.MessageFile(voiceID.String())
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := voiceBox.ToJSON()
	if err != nil || !strings.Contains(encoded, `"voiceLength":2000`) {
		t.Fatalf("voice metadata = %s, %v", encoded, err)
	}
	profile.cachedFile.FileName = "../unsafe"
	fallback, err := p.MessageFile(fileID.String())
	if err != nil || fallback.Name != "file.bin" {
		t.Fatalf("fallback box = %+v, %v", fallback, err)
	}
	profile.cachedFile = wxprofile.CachedBytes{FileName: "empty.txt"}
	empty, err := p.MessageFile(fileID.String())
	if err != nil {
		t.Fatal(err)
	}
	if data, err := empty.ToBytes(); err != nil || len(data) != 0 || empty.Name != "empty.txt" {
		t.Fatalf("empty box = %q/%q, %v", empty.Name, data, err)
	}
	profile.mediaErr = wxprofile.ErrUnsupportedMedia
	if _, err := p.MessageFile(fileID.String()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported media error = %v", err)
	}
	profile.mediaErr = nil
	missingID := makeID("9")
	if _, err := p.MessageFile(missingID.String()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing media error = %v", err)
	}
	if _, err := p.MessageFile(profile.message.ID.String()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("text message file error = %v", err)
	}
}

type basicProfile struct {
	message wxprofile.Message
}

func (b *basicProfile) Contacts(wxprofile.ListQuery) ([]wxprofile.Contact, error) {
	return nil, nil
}
func (b *basicProfile) Contact(string) (wxprofile.Contact, error) {
	return wxprofile.Contact{}, wxprofile.ErrNotCached
}
func (b *basicProfile) Groups(wxprofile.ListQuery) ([]wxprofile.Group, error) {
	return nil, nil
}
func (b *basicProfile) Group(string) (wxprofile.Group, error) {
	return wxprofile.Group{}, wxprofile.ErrNotCached
}
func (b *basicProfile) GroupMembers(string, wxprofile.ListQuery) ([]wxprofile.GroupMember, error) {
	return nil, nil
}
func (b *basicProfile) Threads(wxprofile.ListQuery) ([]wxprofile.Thread, error) {
	return nil, nil
}

func (b *basicProfile) Messages(wxprofile.MessageQuery) ([]wxprofile.Message, error) {
	return []wxprofile.Message{b.message}, nil
}
func (b *basicProfile) Message(wxprofile.MessageID) (wxprofile.Message, error) {
	return b.message, nil
}

func TestMessageFileWithoutMediaInterfaces(t *testing.T) {
	messageID := wxprofile.MessageID{
		Database: "message/message_0.db",
		Table:    "Msg_00000000000000000000000000000001",
		LocalID:  "1",
	}
	for _, messageType := range []int64{3, 34, 43, 49} {
		profile := &basicProfile{message: wxprofile.Message{ID: messageID, Type: messageType}}
		p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: newTestSession(), profile: profile})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := p.MessageFile(messageID.String()); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("type %d error = %v", messageType, err)
		}
		p.Stop()
	}
}

type fakeRuntime struct {
	mu sync.Mutex

	ownUsername string
	closed      bool

	sendResult      driver.SendReceipt
	sendErr         error
	sendDestination string
	sendContent     string
	sendKey         string
	sendSource      string

	appResult      driver.AppSendReceipt
	appErr         error
	appDestination string
	appContent     string
	appKey         string
	appCreatedAt   time.Time
	appCalls       int

	fileResult      driver.FileSendReceipt
	fileErr         error
	fileDestination string
	fileName        string
	fileData        []byte
	fileKey         string
	fileCreatedAt   time.Time
	fileDeadline    time.Time
	fileCalls       int

	imageResult      driver.ImageSendReceipt
	imageErr         error
	imageDestination string
	imageName        string
	imageData        []byte
	imageKey         string
	imageCreatedAt   time.Time
	imageDeadline    time.Time
	imageCalls       int

	recallResult  driver.RecallReceipt
	recallErr     error
	recallRequest driver.RecallRequest
	recallCalls   int

	roomResult  driver.RoomMutationReceipt
	roomErr     error
	roomAction  string
	roomID      string
	roomName    string
	roomTopic   string
	roomMembers []string
	roomCalls   int
	clearCalls  int

	friendResult driver.FriendSearchResult
	friendErr    error
	searchQuery  string
	addUsername  string
	addMessage   string
	friendCalls  int
	addCalls     int
	acceptUser   string
	acceptTicket string
	acceptScene  uint32
	acceptCalls  int
	acceptErr    error

	contactResult driver.ContactMutationReceipt
	contactErr    error
	contactID     string
	contactAlias  string
	contactCalls  int

	syncBatches []driver.SyncBatch
	syncErr     error
	syncCalls   int
	blockSync   bool
	syncStarted chan struct{}

	cursor         driver.SyncCursor
	cursorErr      error
	cursorLoads    int
	cursorSaves    int
	lastSyncCursor driver.SyncCursor
	saveStarted    chan struct{}

	logoutErr   error
	logoutCalls int
}

func (f *fakeRuntime) OwnUsername() string {
	if f.ownUsername != "" {
		return f.ownUsername
	}
	return "wxid_synthetic"
}

func (f *fakeRuntime) SendText(_ context.Context, destination, content string, opts driver.SendOptions) (driver.SendReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendDestination = destination
	f.sendContent = content
	f.sendKey = opts.IdempotencyKey
	f.sendSource = opts.Source
	return f.sendResult, f.sendErr
}

func (f *fakeRuntime) SendApp(_ context.Context, destination, content string, opts driver.SendOptions) (driver.AppSendReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appCalls++
	f.appDestination = destination
	f.appContent = content
	f.appKey = opts.IdempotencyKey
	f.appCreatedAt = opts.CreatedAt
	return f.appResult, f.appErr
}

func (f *fakeRuntime) SendFile(ctx context.Context, destination, fileName string, data []byte, opts driver.SendOptions) (driver.FileSendReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fileCalls++
	f.fileDestination = destination
	f.fileName = fileName
	f.fileData = append([]byte(nil), data...)
	f.fileKey = opts.IdempotencyKey
	f.fileCreatedAt = opts.CreatedAt
	f.fileDeadline, _ = ctx.Deadline()
	return f.fileResult, f.fileErr
}

func (f *fakeRuntime) SendImage(ctx context.Context, destination, fileName string, data []byte, opts driver.SendOptions) (driver.ImageSendReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imageCalls++
	f.imageDestination = destination
	f.imageName = fileName
	f.imageData = append([]byte(nil), data...)
	f.imageKey = opts.IdempotencyKey
	f.imageCreatedAt = opts.CreatedAt
	f.imageDeadline, _ = ctx.Deadline()
	return f.imageResult, f.imageErr
}

func (f *fakeRuntime) Recall(_ context.Context, request driver.RecallRequest) (driver.RecallReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recallCalls++
	f.recallRequest = request
	return f.recallResult, f.recallErr
}

func (f *fakeRuntime) CreateRoom(_ context.Context, members []string, name string) (driver.RoomMutationReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roomCalls++
	f.roomAction = "create"
	f.roomMembers = append([]string(nil), members...)
	f.roomTopic = name
	return f.roomResult, f.roomErr
}

func (f *fakeRuntime) AddRoomMembers(_ context.Context, roomID string, members []string) (driver.RoomMutationReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roomCalls++
	f.roomAction = "add"
	f.roomID = roomID
	f.roomMembers = append([]string(nil), members...)
	return f.roomResult, f.roomErr
}

func (f *fakeRuntime) RemoveRoomMembers(_ context.Context, roomID string, members []string) (driver.RoomMutationReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roomCalls++
	f.roomAction = "remove"
	f.roomID = roomID
	f.roomMembers = append([]string(nil), members...)
	return f.roomResult, f.roomErr
}

func (f *fakeRuntime) RenameRoom(_ context.Context, roomID, name string) (driver.RoomMutationReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roomCalls++
	f.roomAction = "rename"
	f.roomID = roomID
	f.roomName = name
	return f.roomResult, f.roomErr
}

func (f *fakeRuntime) LeaveRoom(_ context.Context, roomID string) (driver.RoomMutationReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roomCalls++
	f.roomAction = "leave"
	f.roomID = roomID
	return f.roomResult, f.roomErr
}

func (f *fakeRuntime) SearchFriend(_ context.Context, query string) (driver.FriendSearchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.friendCalls++
	f.searchQuery = query
	return f.friendResult, f.friendErr
}

func (f *fakeRuntime) AddFriend(_ context.Context, username, message string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addCalls++
	f.addUsername = username
	f.addMessage = message
	return f.friendErr
}

func (f *fakeRuntime) ClearRoomAnnouncement(_ context.Context, roomID string) (driver.RoomMutationReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clearCalls++
	f.roomID = roomID
	return f.roomResult, f.roomErr
}

func (f *fakeRuntime) SetContactAlias(_ context.Context, contactID, alias string) (driver.ContactMutationReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contactCalls++
	f.contactID = contactID
	f.contactAlias = alias
	return f.contactResult, f.contactErr
}

func (f *fakeRuntime) AcceptFriend(_ context.Context, username, ticket string, scene uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acceptCalls++
	f.acceptUser = username
	f.acceptTicket = ticket
	f.acceptScene = scene
	return f.acceptErr
}

func (f *fakeRuntime) Sync(ctx context.Context, cursor driver.SyncCursor) (driver.SyncBatch, error) {
	f.mu.Lock()
	f.syncCalls++
	f.lastSyncCursor = append(driver.SyncCursor(nil), cursor...)
	if f.syncStarted != nil {
		select {
		case <-f.syncStarted:
		default:
			close(f.syncStarted)
		}
	}
	if f.syncErr != nil {
		err := f.syncErr
		f.mu.Unlock()
		return driver.SyncBatch{}, err
	}
	if len(f.syncBatches) > 0 {
		batch := f.syncBatches[0]
		f.syncBatches = f.syncBatches[1:]
		f.mu.Unlock()
		return batch, nil
	}
	block := f.blockSync
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return driver.SyncBatch{}, ctx.Err()
	}
	return driver.SyncBatch{Cursor: cursor}, nil
}

func (f *fakeRuntime) LoadSyncCursor(context.Context) (driver.SyncCursor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cursorLoads++
	if f.cursorErr != nil {
		return nil, f.cursorErr
	}
	return append(driver.SyncCursor(nil), f.cursor...), nil
}

func (f *fakeRuntime) SaveSyncCursor(_ context.Context, cursor driver.SyncCursor) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cursorSaves++
	f.cursor = append(driver.SyncCursor(nil), cursor...)
	if f.saveStarted != nil {
		select {
		case <-f.saveStarted:
		default:
			close(f.saveStarted)
		}
	}
	return nil
}

func (f *fakeRuntime) Logout(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logoutCalls++
	return f.logoutErr
}

func (f *fakeRuntime) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func syncString(value string) *string { return &value }

func TestMessageSendTextStoppedSession(t *testing.T) {
	runtime := &fakeRuntime{sendErr: driver.ErrSessionStopped}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	_, err = p.MessageSendText("id", "text")
	if !errors.Is(err, driver.ErrSessionStopped) {
		t.Fatalf("error = %v", err)
	}
	if errors.Is(err, ErrSendUncertain) {
		t.Fatal("stopped session reported an uncertain send")
	}
}

func TestMessageSendTextWithoutRuntime(t *testing.T) {
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.MessageSendText("id", "text"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("error = %v", err)
	}
}

func TestMessageSendText(t *testing.T) {
	runtime := &fakeRuntime{sendResult: driver.SendReceipt{
		Accepted:                   true,
		ServerMessageID:            syncString("999"),
		ReturnedDestinationMatches: true,
		ReturnedClientIDMatches:    true,
	}}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	id, err := p.MessageSendText("alice", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if id == "" || runtime.sendDestination != "alice" || runtime.sendContent != "hello" ||
		runtime.sendKey == "" || runtime.sendSource != "" {
		t.Fatalf("send = %q, %+v", id, runtime)
	}
	message, err := p.MessageRawPayload(id)
	if err != nil {
		t.Fatal(err)
	}
	if message.Text != "hello" || message.Type != schemas.MessageTypeText || message.TalkerId != "wxid_synthetic" {
		t.Fatalf("message = %+v", message)
	}
	search, err := p.MessageSearch(&schemas.MessageQueryFilter{Text: "hello"})
	if err != nil || len(search) != 1 || search[0] != id {
		t.Fatalf("search = %v, %v", search, err)
	}
}

func TestMessageSendTextMentions(t *testing.T) {
	runtime := &fakeRuntime{sendResult: driver.SendReceipt{
		Accepted:                   true,
		ServerMessageID:            syncString("999"),
		ReturnedDestinationMatches: true,
		ReturnedClientIDMatches:    true,
	}}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	id, err := p.MessageSendText("room@chatroom", "@Alice hello", "alice", "bob")
	if err != nil || id == "" {
		t.Fatalf("send = %q, %v", id, err)
	}
	const wantSource = "<msgsource><atuserlist>alice,bob</atuserlist><alnode><fr>1</fr></alnode></msgsource>"
	if runtime.sendSource != wantSource || runtime.sendContent != "@Alice hello" {
		t.Fatalf("mention send = %q, %q", runtime.sendSource, runtime.sendContent)
	}
}

func TestMessageSendTextInvalidMentions(t *testing.T) {
	runtime := &fakeRuntime{}
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	cases := [][]string{
		{"alice", "alice"},
		{""},
		{"bad id"},
		{"notify@all"},
		{strings.Repeat("a", maxMentionIDBytes+1)},
		make([]string, maxMentionIDs+1),
	}
	for _, ids := range cases {
		if _, err := p.MessageSendText("room@chatroom", "text", ids...); !errors.Is(err, ErrInvalidMention) {
			t.Fatalf("mentions %v error = %v", ids, err)
		}
	}
	if runtime.sendKey != "" {
		t.Fatal("invalid mention list was sent")
	}
}

func TestMessageSendTextRejections(t *testing.T) {
	cases := []struct {
		name   string
		result driver.SendReceipt
		err    error
		want   error
	}{
		{"rejected", driver.SendReceipt{Accepted: false, OuterCode: 5}, nil, nil},
		{"uncertain", driver.SendReceipt{Accepted: true, ServerMessageID: syncString("1"), ReturnedDestinationMatches: false, ReturnedClientIDMatches: true}, nil, ErrSendUncertain},
		{"transport", driver.SendReceipt{}, errors.New("transport"), ErrSendUncertain},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runtime := &fakeRuntime{sendResult: c.result, sendErr: c.err}
			p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: runtime})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			_, err = p.MessageSendText("alice", "hello")
			if err == nil {
				t.Fatal("send accepted")
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("error = %v, want %v", err, c.want)
			}
		})
	}
}

func TestSyncEmitsMessage(t *testing.T) {
	text := "hello from sync"
	sender := "alice"
	runtime := &fakeRuntime{syncBatches: []driver.SyncBatch{{
		Cursor: []byte{1},
		Messages: []driver.SyncMessage{{
			Peer:      "alice",
			SenderID:  &sender,
			Type:      1,
			Text:      &text,
			CreatedAt: time.Unix(1700000000, 0),
			DedupeKey: "server:alice:42",
		}},
	}}}
	p, err := newWithDriver(Options{SyncInterval: time.Millisecond}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	messages := make(chan string, 2)
	p.On(schemas.PuppetEventNameMessage, func(i ...interface{}) {
		messages <- i[0].(*schemas.EventMessagePayload).MessageId
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	var id string
	select {
	case id = <-messages:
	case <-time.After(2 * time.Second):
		t.Fatal("message event timeout")
	}
	message, err := p.MessageRawPayload(id)
	if err != nil {
		t.Fatal(err)
	}
	if message.Text != "hello from sync" || message.Type != schemas.MessageTypeText || message.TalkerId != "alice" || message.RoomId != "" {
		t.Fatalf("message = %+v", message)
	}
	select {
	case extra := <-messages:
		t.Fatalf("duplicate message event: %s", extra)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestSyncUsesPersistedCursor(t *testing.T) {
	runtime := &fakeRuntime{
		cursor:      []byte("saved-cursor"),
		syncBatches: []driver.SyncBatch{{Cursor: []byte("next-cursor")}},
		saveStarted: make(chan struct{}),
	}
	p, err := newWithDriver(Options{SyncInterval: time.Millisecond}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	select {
	case <-runtime.saveStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("cursor save timeout")
	}
	runtime.mu.Lock()
	lastCursor := append([]byte(nil), runtime.lastSyncCursor...)
	loads, saves, stored := runtime.cursorLoads, runtime.cursorSaves, append([]byte(nil), runtime.cursor...)
	runtime.mu.Unlock()
	if !bytes.Equal(lastCursor, []byte("saved-cursor")) {
		t.Fatalf("sync used cursor %q", lastCursor)
	}
	if loads < 1 || saves < 1 || !bytes.Equal(stored, []byte("next-cursor")) {
		t.Fatalf("cursor store = %d/%d/%q", loads, saves, stored)
	}
}

func TestSyncDeduplicatesServerMessages(t *testing.T) {
	text := "hello once"
	sender := "alice"
	batch := driver.SyncBatch{
		Cursor: []byte{1},
		Messages: []driver.SyncMessage{{
			Peer:      "alice",
			SenderID:  &sender,
			Type:      1,
			Text:      &text,
			CreatedAt: time.Unix(1700000000, 0),
			DedupeKey: "server:alice:99",
		}},
	}
	runtime := &fakeRuntime{syncBatches: []driver.SyncBatch{batch, batch}}
	p, err := newWithDriver(Options{SyncInterval: time.Millisecond}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	messages := make(chan string, 4)
	p.On(schemas.PuppetEventNameMessage, func(i ...interface{}) {
		messages <- i[0].(*schemas.EventMessagePayload).MessageId
	})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	select {
	case <-messages:
	case <-time.After(2 * time.Second):
		t.Fatal("message event timeout")
	}
	select {
	case extra := <-messages:
		t.Fatalf("duplicate event: %s", extra)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestStopCancelsSync(t *testing.T) {
	runtime := &fakeRuntime{blockSync: true, syncStarted: make(chan struct{})}
	p, err := newWithDriver(Options{SyncInterval: time.Millisecond}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runtime.syncStarted:
	case <-time.After(time.Second):
		t.Fatal("sync did not start")
	}
	stopped := make(chan struct{})
	go func() {
		p.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not cancel sync")
	}
}

type pushRuntime struct {
	*fakeRuntime
	notifications chan struct{}
}

func (f *pushRuntime) PollPush(ctx context.Context) (driver.PushNotification, bool, error) {
	select {
	case <-f.notifications:
		return driver.PushNotification{Command: 24, Selector: 1}, true, nil
	case <-ctx.Done():
		return driver.PushNotification{}, false, nil
	}
}

func (f *pushRuntime) Keepalive(context.Context) error { return nil }

func TestPushNotificationTriggersSync(t *testing.T) {
	runtime := &pushRuntime{fakeRuntime: newTestSession(), notifications: make(chan struct{}, 1)}
	p, err := newWithDriver(Options{SyncInterval: time.Hour}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	waitSyncCalls := func(want int) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for {
			runtime.mu.Lock()
			calls := runtime.syncCalls
			runtime.mu.Unlock()
			if calls >= want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("sync calls = %d, want at least %d", calls, want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	waitSyncCalls(1)
	runtime.notifications <- struct{}{}
	waitSyncCalls(2)
}

func TestPushSessionStopCancelsWait(t *testing.T) {
	runtime := &pushRuntime{fakeRuntime: newTestSession(), notifications: make(chan struct{})}
	p, err := newWithDriver(Options{SyncInterval: time.Hour}, driverConfig{account: runtime})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		runtime.mu.Lock()
		calls := runtime.syncCalls
		runtime.mu.Unlock()
		if calls >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("initial sync did not run")
		}
		time.Sleep(time.Millisecond)
	}
	stopped := make(chan struct{})
	go func() {
		p.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel push wait")
	}
}

func TestSyncDoesNotStartWhenStopped(t *testing.T) {
	session := newTestSession()
	p, err := newWithDriver(Options{}, driverConfig{account: session})
	if err != nil {
		t.Fatal(err)
	}
	p.startSync()
	p.mu.Lock()
	active := p.syncCancel != nil
	p.mu.Unlock()
	if active {
		t.Fatal("sync started while stopped")
	}
}

func TestLoginSessionIsClosedOnStop(t *testing.T) {
	session := newTestSession()
	attempt := &fakeAttempt{qr: []byte("synthetic png"), session: session}
	p, err := newWithDriver(Options{PollInterval: time.Millisecond, LoginTimeout: time.Second, DisableSync: true}, driverConfig{login: &fakeLogin{attempt: attempt}})
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 1)
	p.On(schemas.PuppetEventNameReady, func(...interface{}) { ready <- struct{}{} })
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("ready event timeout")
	}
	p.Stop()
	session.mu.Lock()
	closed, calls := session.closed, session.logoutCalls
	session.mu.Unlock()
	if !closed {
		t.Fatal("login session was not closed")
	}
	if calls != 0 {
		t.Fatalf("stop submitted %d native logout calls", calls)
	}
}

func TestExternalSessionIsCallerOwned(t *testing.T) {
	session := newTestSession()
	p, err := newWithDriver(Options{DisableSync: true}, driverConfig{account: session})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	p.Stop()
	session.mu.Lock()
	closed, calls := session.closed, session.logoutCalls
	session.mu.Unlock()
	if closed {
		t.Fatal("puppet closed a caller-owned session")
	}
	if calls != 0 {
		t.Fatalf("stop submitted %d native logout calls", calls)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
}
