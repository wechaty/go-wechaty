package puppetlinux

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"
	"github.com/wechaty/go-wechaty/wechaty/user"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/client"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/storage/credential"
)

type sdkTestLoginService struct {
	session driver.AccountSession
}

func (f sdkTestLoginService) Start(context.Context, string) (driver.LoginAttempt, error) {
	return &sdkTestAttempt{session: f.session}, nil
}

type sdkTestAttempt struct {
	session driver.AccountSession
	polls   int
}

func (a *sdkTestAttempt) Challenge() driver.LoginChallenge {
	return driver.LoginChallenge{QRCode: []byte("fake-png"), ExpiresAt: time.Now().Add(time.Minute)}
}

func (a *sdkTestAttempt) Poll(context.Context) (driver.LoginStatus, error) {
	a.polls++
	return driver.LoginApproved, nil
}

func (a *sdkTestAttempt) Complete(context.Context) (driver.AccountSession, error) {
	return a.session, nil
}

func (a *sdkTestAttempt) Close() {}

type fakeExportableSession struct {
	mu        sync.Mutex
	username  string
	state     *client.AccountState
	loggedOut bool
	closed    bool
}

func (s *fakeExportableSession) OwnUsername() string { return s.username }
func (s *fakeExportableSession) ExportState() *client.AccountState {
	if s.state == nil {
		return nil
	}
	cp := *s.state
	cp.Cookie = append([]byte(nil), s.state.Cookie...)
	cp.SessionKey = append([]byte(nil), s.state.SessionKey...)
	cp.RequestKey = append([]byte(nil), s.state.RequestKey...)
	cp.ResponseKey = append([]byte(nil), s.state.ResponseKey...)
	return &cp
}
func (s *fakeExportableSession) SendText(context.Context, string, string, driver.SendOptions) (driver.SendReceipt, error) {
	return driver.SendReceipt{}, nil
}
func (s *fakeExportableSession) SendApp(context.Context, string, string, driver.SendOptions) (driver.AppSendReceipt, error) {
	return driver.AppSendReceipt{}, nil
}
func (s *fakeExportableSession) SendFile(context.Context, string, string, []byte, driver.SendOptions) (driver.FileSendReceipt, error) {
	return driver.FileSendReceipt{}, nil
}
func (s *fakeExportableSession) SendImage(context.Context, string, string, []byte, driver.SendOptions) (driver.ImageSendReceipt, error) {
	return driver.ImageSendReceipt{}, nil
}
func (s *fakeExportableSession) Recall(context.Context, driver.RecallRequest) (driver.RecallReceipt, error) {
	return driver.RecallReceipt{}, nil
}
func (s *fakeExportableSession) CreateRoom(context.Context, []string, string) (driver.RoomMutationReceipt, error) {
	return driver.RoomMutationReceipt{}, nil
}
func (s *fakeExportableSession) AddRoomMembers(context.Context, string, []string) (driver.RoomMutationReceipt, error) {
	return driver.RoomMutationReceipt{}, nil
}
func (s *fakeExportableSession) RemoveRoomMembers(context.Context, string, []string) (driver.RoomMutationReceipt, error) {
	return driver.RoomMutationReceipt{}, nil
}
func (s *fakeExportableSession) RenameRoom(context.Context, string, string) (driver.RoomMutationReceipt, error) {
	return driver.RoomMutationReceipt{}, nil
}
func (s *fakeExportableSession) LeaveRoom(context.Context, string) (driver.RoomMutationReceipt, error) {
	return driver.RoomMutationReceipt{}, nil
}
func (s *fakeExportableSession) ClearRoomAnnouncement(context.Context, string) (driver.RoomMutationReceipt, error) {
	return driver.RoomMutationReceipt{}, nil
}
func (s *fakeExportableSession) SearchFriend(context.Context, string) (driver.FriendSearchResult, error) {
	return driver.FriendSearchResult{}, nil
}
func (s *fakeExportableSession) AddFriend(context.Context, string, string) error { return nil }
func (s *fakeExportableSession) AcceptFriend(context.Context, string, string, uint32) error {
	return nil
}
func (s *fakeExportableSession) SetContactAlias(context.Context, string, string) (driver.ContactMutationReceipt, error) {
	return driver.ContactMutationReceipt{}, nil
}
func (s *fakeExportableSession) Sync(context.Context, driver.SyncCursor) (driver.SyncBatch, error) {
	return driver.SyncBatch{}, nil
}
func (s *fakeExportableSession) LoadSyncCursor(context.Context) (driver.SyncCursor, error) {
	return nil, nil
}
func (s *fakeExportableSession) SaveSyncCursor(context.Context, driver.SyncCursor) error {
	return nil
}
func (s *fakeExportableSession) Logout(context.Context) error {
	s.mu.Lock()
	s.loggedOut = true
	s.mu.Unlock()
	return nil
}
func (s *fakeExportableSession) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func validTestAccountState(t *testing.T) *client.AccountState {
	t.Helper()
	dev, err := client.NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	return &client.AccountState{
		Schema:      1,
		Device:      *dev,
		UIN:         98765,
		OwnUsername: "wxid_sdk_bot",
		Cookie:      []byte{1, 2, 3},
		SessionKey:  bytes.Repeat([]byte{4}, 16),
		RequestKey:  bytes.Repeat([]byte{5}, 24),
		ResponseKey: bytes.Repeat([]byte{6}, 24),
		AutoAuthKey: []byte("auto-key"),
		KeyInfo:     []byte("key-info"),
		AuthSnapshot: client.AuthSnapshot{
			Response: []byte("r"), Auth: []byte("a"), Account: []byte("ac"),
			Network: []byte("n"), AXAuth: []byte("ax"),
		},
		LongHost:  "long.weixin.qq.com",
		ShortHost: "short.weixin.qq.com",
	}
}

func TestPuppetLinuxPersistsCredentialsAndClearsOnLogout(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "sdk-state")
	session := &fakeExportableSession{
		username: "wxid_sdk_bot",
		state:    validTestAccountState(t),
	}

	p, err := newPuppetLinuxWithContext(context.Background(), Options{
		StateDir:     stateDir,
		PollInterval: 5 * time.Millisecond,
		DisableSync:  true,
	}, driverConfig{
		login: sdkTestLoginService{session: session},
	})
	if err != nil {
		t.Fatalf("newPuppetLinuxWithContext: %v", err)
	}
	defer func() { _ = p.Close() }()

	bot := wechaty.NewWechaty(
		wechaty.WithPuppet(p),
		wechaty.WithName(filepath.Join(t.TempDir(), "bot")),
	)

	loggedIn := make(chan string, 1)
	bot.OnLogin(func(_ *wechaty.Context, self *user.ContactSelf) {
		loggedIn <- self.ID()
	})
	if err := bot.Start(); err != nil {
		t.Fatalf("bot.Start: %v", err)
	}
	select {
	case id := <-loggedIn:
		if id != "wxid_sdk_bot" {
			t.Fatalf("login id = %q", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for login")
	}

	// Verify encrypted ticket was persisted to StateDir with 0600 permissions.
	ticketPath := filepath.Join(stateDir, "ticket.bin")
	if info, err := os.Lstat(ticketPath); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("expected private ticket.bin: %v", err)
	}
	cs, err := credential.Open(stateDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := cs.Load(context.Background())
	if err != nil || loaded == nil || loaded.OwnUsername != "wxid_sdk_bot" {
		t.Fatalf("loaded credential = %v, %v", loaded, err)
	}
	loaded.Zero()
	_ = cs.Close()

	// Explicit Logout clears saved credentials so next startup won't reuse a revoked ticket.
	if err := p.Logout(); err != nil {
		t.Fatalf("p.Logout: %v", err)
	}
	if !session.loggedOut {
		t.Fatal("underlying session Logout not called")
	}
	if _, err := os.Lstat(ticketPath); !os.IsNotExist(err) {
		t.Fatalf("expected ticket.bin removed after Logout, err=%v", err)
	}
	_ = schemas.PuppetEventNameReady
}

func TestPuppetLinuxPublicConstructorsAndStores(t *testing.T) {
	p, err := NewPuppetLinux(Options{
		DisablePersistence: true,
		DisableSync:        true,
	})
	if err != nil {
		t.Fatalf("NewPuppetLinux: %v", err)
	}
	if p.RecoveryMethod() != "qr" {
		t.Fatalf("RecoveryMethod() = %q, want qr", p.RecoveryMethod())
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Idempotent second Close.
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	mem := NewMemoryStore()
	if mem == nil {
		t.Fatal("NewMemoryStore returned nil")
	}
	localDir := filepath.Join(t.TempDir(), "local-store")
	local, err := NewLocalStore(localDir)
	if err != nil || local == nil {
		t.Fatalf("NewLocalStore = %v, %v", local, err)
	}
	if _, err := StaticKeyProvider([]byte("short")).Key(); err == nil {
		t.Fatal("expected error for invalid static key length")
	}
	kp := StaticKeyProvider(bytes.Repeat([]byte{0x42}, 32))
	key, err := kp.Key()
	if err != nil || len(key) != 32 {
		t.Fatalf("StaticKeyProvider.Key = %d, %v", len(key), err)
	}
}

func TestFileSyncStorePersistsCursorAcrossSessionReopen(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "sdk-sync-state")
	creds, err := credential.Open(stateDir, nil)
	if err != nil {
		t.Fatalf("credential.Open: %v", err)
	}
	defer func() { _ = creds.Close() }()

	cursorStore, err := client.NewFileSyncStore(stateDir, creds.Key())
	if err != nil {
		t.Fatalf("NewFileSyncStore: %v", err)
	}
	defer func() { _ = cursorStore.Close() }()

	session, err := credential.PersistAndOpenSession(creds, validTestAccountState(t), client.AccountOptions{
		SyncStore: cursorStore,
	})
	if err != nil {
		t.Fatalf("PersistAndOpenSession: %v", err)
	}
	defer func() { _ = session.Close() }()

	wantCursor := driver.SyncCursor("sync-cursor-v1")
	if err := session.SaveSyncCursor(context.Background(), wantCursor); err != nil {
		t.Fatalf("SaveSyncCursor: %v", err)
	}

	matches, err := filepath.Glob(filepath.Join(stateDir, "sync-cursor-*.bin"))
	if err != nil {
		t.Fatalf("Glob sync-cursor: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("expected 1 sync-cursor-*.bin file under %s, got %v", stateDir, matches)
	}
	info, err := os.Lstat(matches[0])
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("expected private 0600 permissions on %s: %v", matches[0], err)
	}

	reloadedState, err := creds.Load(context.Background())
	if err != nil {
		t.Fatalf("creds.Load: %v", err)
	}
	reopened, err := credential.PersistAndOpenSession(creds, reloadedState, client.AccountOptions{
		SyncStore: cursorStore,
	})
	if err != nil {
		t.Fatalf("reopen PersistAndOpenSession: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	gotCursor, err := reopened.LoadSyncCursor(context.Background())
	if err != nil {
		t.Fatalf("LoadSyncCursor: %v", err)
	}
	if !bytes.Equal(gotCursor, wantCursor) {
		t.Fatalf("LoadSyncCursor = %q, want %q", gotCursor, wantCursor)
	}
}

func TestPuppetLinuxCustomStoreOfflineRecoveryFallback(t *testing.T) {
	mem := NewMemoryStore()
	kp := StaticKeyProvider(bytes.Repeat([]byte{0x5a}, 32))
	session := &fakeExportableSession{
		username: "wxid_mem_bot",
		state:    validTestAccountState(t),
	}

	p1, err := newPuppetLinuxWithContext(context.Background(), Options{
		Store:        mem,
		KeyProvider:  kp,
		PollInterval: 5 * time.Millisecond,
		DisableSync:  true,
	}, driverConfig{
		login: sdkTestLoginService{session: session},
	})
	if err != nil {
		t.Fatalf("first newPuppetLinuxWithContext: %v", err)
	}
	loggedIn := make(chan string, 1)
	p1.On(schemas.PuppetEventNameLogin, func(args ...interface{}) {
		loggedIn <- args[0].(*schemas.EventLoginPayload).ContactId
	})
	if err := p1.Start(); err != nil {
		_ = p1.Close()
		t.Fatalf("p1.Start: %v", err)
	}
	select {
	case id := <-loggedIn:
		if id != "wxid_mem_bot" {
			t.Fatalf("login id = %q", id)
		}
	case <-time.After(2 * time.Second):
		_ = p1.Close()
		t.Fatal("timed out waiting for initial login")
	}
	_ = p1.Close()

	var (
		mu     sync.Mutex
		events []RecoveryEvent
	)
	p2, err := NewPuppetLinuxWithContext(context.Background(), Options{
		Store:           mem,
		KeyProvider:     kp,
		DisableSync:     true,
		RecoveryTimeout: 200 * time.Millisecond,
		Transport: TransportOptions{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("offline dial")
			},
		},
		OnRecoveryEvent: func(ev RecoveryEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("second NewPuppetLinuxWithContext: %v", err)
	}
	defer func() { _ = p2.Close() }()

	if p2.RecoveryMethod() != "qr" {
		t.Fatalf("RecoveryMethod() = %q, want qr", p2.RecoveryMethod())
	}
	mu.Lock()
	defer mu.Unlock()
	var sawFallback bool
	for _, ev := range events {
		if ev.Stage == "qr" && ev.Message == "recovery failed; falling back to QR" && ev.Err != nil {
			sawFallback = true
		}
	}
	if !sawFallback {
		t.Fatalf("expected qr fallback event, got %+v", events)
	}
}

func saveTestCreds(t *testing.T, dir string, st *client.AccountState) {
	t.Helper()
	cs, err := credential.Open(dir, nil)
	if err != nil {
		t.Fatalf("credential.Open: %v", err)
	}
	if err := cs.Save(context.Background(), st); err != nil {
		_ = cs.Close()
		t.Fatalf("cs.Save: %v", err)
	}
	if err := cs.Close(); err != nil {
		t.Fatalf("cs.Close: %v", err)
	}
}

func TestPuppetLinuxSuccessfulRecoveryLifecycleAndCleanup(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "rec-state")
	saveTestCreds(t, stateDir, validTestAccountState(t))
	ticketPath := filepath.Join(stateDir, "ticket.bin")

	recSess := &fakeExportableSession{
		username: "wxid_sdk_bot",
		state:    validTestAccountState(t),
	}
	var (
		mu     sync.Mutex
		events []RecoveryEvent
	)
	p, err := newPuppetLinuxWithContext(context.Background(), Options{
		StateDir:        stateDir,
		PollInterval:    5 * time.Millisecond,
		DisableSync:     true,
		RecoveryTimeout: time.Second,
		OnRecoveryEvent: func(ev RecoveryEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	}, driverConfig{
		recoverSession: func(_ context.Context, _ *client.LoginClient, _ *credential.Store, _ *client.AccountState, _ client.AccountOptions, _ string, onEvent func(credential.RecoveryEvent)) (driver.AccountSession, string, error) {
			if onEvent != nil {
				onEvent(credential.RecoveryEvent{Stage: "auto-auth", Message: "renewing session"})
			}
			return recSess, "auto-auth", nil
		},
	})
	if err != nil {
		t.Fatalf("newPuppetLinuxWithContext: %v", err)
	}
	if p.RecoveryMethod() != "auto-auth" {
		t.Fatalf("RecoveryMethod() = %q, want auto-auth", p.RecoveryMethod())
	}
	mu.Lock()
	var sawAutoAuth bool
	for _, ev := range events {
		if ev.Stage == "auto-auth" && ev.Message == "renewing session" {
			sawAutoAuth = true
		}
	}
	mu.Unlock()
	if !sawAutoAuth {
		t.Fatalf("expected forwarded auto-auth event, got %+v", events)
	}

	loginCh := make(chan string, 1)
	readyCh := make(chan struct{}, 1)
	p.On(schemas.PuppetEventNameLogin, func(args ...interface{}) {
		loginCh <- args[0].(*schemas.EventLoginPayload).ContactId
	})
	p.On(schemas.PuppetEventNameReady, func(...interface{}) {
		readyCh <- struct{}{}
	})
	if err := p.Start(); err != nil {
		_ = p.Close()
		t.Fatalf("p.Start: %v", err)
	}
	select {
	case id := <-loginCh:
		if id != "wxid_sdk_bot" {
			t.Fatalf("login id = %q", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for login event")
	}
	select {
	case <-readyCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ready event")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("p.Close: %v", err)
	}
	recSess.mu.Lock()
	recClosed := recSess.closed
	recSess.mu.Unlock()
	if !recClosed {
		t.Fatal("expected Close() to close owned recovered session")
	}
	if _, err := os.Lstat(ticketPath); err != nil {
		t.Fatalf("expected ticket.bin to persist after Close(), got %v", err)
	}

	// Logout should both close the owned session and clear persisted ticket.bin.
	recSess2 := &fakeExportableSession{
		username: "wxid_sdk_bot",
		state:    validTestAccountState(t),
	}
	p2, err := newPuppetLinuxWithContext(context.Background(), Options{
		StateDir:     stateDir,
		PollInterval: 5 * time.Millisecond,
		DisableSync:  true,
	}, driverConfig{
		recoverSession: func(context.Context, *client.LoginClient, *credential.Store, *client.AccountState, client.AccountOptions, string, func(credential.RecoveryEvent)) (driver.AccountSession, string, error) {
			return recSess2, "session", nil
		},
	})
	if err != nil {
		t.Fatalf("p2 newPuppetLinuxWithContext: %v", err)
	}
	if err := p2.Logout(); err != nil {
		t.Fatalf("p2.Logout: %v", err)
	}
	recSess2.mu.Lock()
	rec2Out := recSess2.loggedOut
	rec2Closed := recSess2.closed
	recSess2.mu.Unlock()
	if !rec2Out || !rec2Closed {
		t.Fatalf("expected Logout to log out and close session, loggedOut=%v closed=%v", rec2Out, rec2Closed)
	}
	if _, err := os.Lstat(ticketPath); !os.IsNotExist(err) {
		t.Fatalf("expected ticket.bin removed after Logout(), err=%v", err)
	}

	// Failure in newWithDriver after recoverSession must close recoveredSession.
	saveTestCreds(t, stateDir, validTestAccountState(t))
	recSess3 := &fakeExportableSession{
		username: "wxid_sdk_bot",
		state:    validTestAccountState(t),
	}
	if _, err := newPuppetLinuxWithContext(context.Background(), Options{
		StateDir:     stateDir,
		PollInterval: -1,
		DisableSync:  true,
	}, driverConfig{
		recoverSession: func(context.Context, *client.LoginClient, *credential.Store, *client.AccountState, client.AccountOptions, string, func(credential.RecoveryEvent)) (driver.AccountSession, string, error) {
			return recSess3, "auto-auth", nil
		},
	}); err == nil {
		t.Fatal("expected error for PollInterval < 0")
	}
	recSess3.mu.Lock()
	rec3Closed := recSess3.closed
	recSess3.mu.Unlock()
	if !rec3Closed {
		t.Fatal("expected recovered session to be closed on constructor failure")
	}
}

func TestPuppetLinuxCorruptTicketAndFreshLogin(t *testing.T) {
	corruptDir := filepath.Join(t.TempDir(), "corrupt")
	if err := os.MkdirAll(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "ticket.bin"), []byte("corrupted-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu     sync.Mutex
		events []RecoveryEvent
	)
	p, err := NewPuppetLinuxWithContext(context.Background(), Options{
		StateDir:    corruptDir,
		DisableSync: true,
		OnRecoveryEvent: func(ev RecoveryEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewPuppetLinuxWithContext(corrupt): %v", err)
	}
	if p.RecoveryMethod() != "qr" {
		t.Fatalf("RecoveryMethod() = %q, want qr", p.RecoveryMethod())
	}
	_ = p.Close()

	mu.Lock()
	var sawInvalid bool
	for _, ev := range events {
		if ev.Stage == "qr" && strings.Contains(ev.Message, "saved credentials invalid") {
			sawInvalid = true
		}
	}
	mu.Unlock()
	if !sawInvalid {
		t.Fatalf("expected invalid credential fallback event, got %+v", events)
	}

	freshDir := filepath.Join(t.TempDir(), "fresh")
	saveTestCreds(t, freshDir, validTestAccountState(t))
	pFresh, err := newPuppetLinuxWithContext(context.Background(), Options{
		StateDir:    freshDir,
		FreshLogin:  true,
		DisableSync: true,
	}, driverConfig{
		recoverSession: func(context.Context, *client.LoginClient, *credential.Store, *client.AccountState, client.AccountOptions, string, func(credential.RecoveryEvent)) (driver.AccountSession, string, error) {
			t.Fatal("recoverSession must not be called when FreshLogin is true")
			return nil, "", nil
		},
	})
	if err != nil {
		t.Fatalf("newPuppetLinuxWithContext(FreshLogin): %v", err)
	}
	defer func() { _ = pFresh.Close() }()
	if pFresh.RecoveryMethod() != "qr" {
		t.Fatalf("FreshLogin RecoveryMethod() = %q, want qr", pFresh.RecoveryMethod())
	}
}

func TestPuppetJoinErrorsAndMultiError(t *testing.T) {
	if got := joinErrors(nil); got != nil {
		t.Fatalf("joinErrors(nil) = %v, want nil", got)
	}
	if got := joinErrors([]error{nil, nil}); got != nil {
		t.Fatalf("joinErrors(all nil) = %v, want nil", got)
	}
	e1 := errors.New("e1")
	if got := joinErrors([]error{nil, e1}); !errors.Is(got, e1) || got.Error() != "e1" {
		t.Fatalf("joinErrors(single) = %v, want %v", got, e1)
	}
	e2 := errors.New("e2")
	joined := joinErrors([]error{nil, e1, nil, e2})
	if joined == nil {
		t.Fatal("joinErrors(multi) = nil")
	}
	var m multiError
	if !errors.As(joined, &m) {
		t.Fatalf("joined error type = %T, want multiError", joined)
	}
	if m.Error() != "e1\ne2" {
		t.Fatalf("multiError.Error() = %q, want %q", m.Error(), "e1\ne2")
	}
	unwrapped := m.Unwrap()
	if len(unwrapped) != 2 || !errors.Is(unwrapped[0], e1) || !errors.Is(unwrapped[1], e2) {
		t.Fatalf("multiError.Unwrap() = %+v", unwrapped)
	}
}
