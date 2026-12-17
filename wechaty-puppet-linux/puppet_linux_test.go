package puppetlinux

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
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
	username  string
	state     *client.AccountState
	loggedOut bool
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
	s.loggedOut = true
	return nil
}
func (s *fakeExportableSession) Close() error { return nil }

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
