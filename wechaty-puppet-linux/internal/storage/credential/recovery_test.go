package credential

import (
	"bytes"
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/client"
)

type fakeRecoveryLogin struct {
	renewFn         func(ctx context.Context, state *client.AccountState, computerName string) (*client.AccountState, error)
	startSavedFn    func(ctx context.Context, state *client.AccountState, computerName string) (*client.LoginAttempt, error)
	pollFn          func(ctx context.Context, attempt *client.LoginAttempt) (client.LoginStatus, error)
	completeFn      func(ctx context.Context, attempt *client.LoginAttempt) (*client.AccountState, error)
	renewCalls      int
	startSavedCalls int
	pollCalls       int
	completeCalls   int
}

func (f *fakeRecoveryLogin) RenewSession(ctx context.Context, state *client.AccountState, computerName string) (*client.AccountState, error) {
	f.renewCalls++
	if f.renewFn != nil {
		return f.renewFn(ctx, state, computerName)
	}
	return nil, errors.New("unexpected RenewSession call")
}

func (f *fakeRecoveryLogin) StartSavedDeviceLogin(ctx context.Context, state *client.AccountState, computerName string) (*client.LoginAttempt, error) {
	f.startSavedCalls++
	if f.startSavedFn != nil {
		return f.startSavedFn(ctx, state, computerName)
	}
	return nil, errors.New("unexpected StartSavedDeviceLogin call")
}

func (f *fakeRecoveryLogin) PollLogin(ctx context.Context, attempt *client.LoginAttempt) (client.LoginStatus, error) {
	f.pollCalls++
	if f.pollFn != nil {
		return f.pollFn(ctx, attempt)
	}
	return client.LoginRejected, errors.New("unexpected PollLogin call")
}

func (f *fakeRecoveryLogin) CompleteLogin(ctx context.Context, attempt *client.LoginAttempt) (*client.AccountState, error) {
	f.completeCalls++
	if f.completeFn != nil {
		return f.completeFn(ctx, attempt)
	}
	return nil, errors.New("unexpected CompleteLogin call")
}

func recoveryTestState(t *testing.T, withAutoAuth bool) *client.AccountState {
	t.Helper()
	st := testState(t)
	if withAutoAuth {
		if len(st.AutoAuthKey) == 0 {
			st.AutoAuthKey = bytes.Repeat([]byte{0x42}, 32)
		}
	} else {
		st.AutoAuthKey = nil
	}
	return st
}

func cloneTestState(st *client.AccountState) *client.AccountState {
	if st == nil {
		return nil
	}
	out := *st
	out.Cookie = append([]byte(nil), st.Cookie...)
	out.SessionKey = append([]byte(nil), st.SessionKey...)
	out.RequestKey = append([]byte(nil), st.RequestKey...)
	out.ResponseKey = append([]byte(nil), st.ResponseKey...)
	out.AutoAuthKey = append([]byte(nil), st.AutoAuthKey...)
	out.KeyInfo = append([]byte(nil), st.KeyInfo...)
	out.DatabasePassword = append([]byte(nil), st.DatabasePassword...)
	return &out
}

func recoveryTestAttempt(t *testing.T, st *client.AccountState) *client.LoginAttempt {
	t.Helper()
	now := uint32(time.Now().Unix())
	return &client.LoginAttempt{
		Schema:       1,
		Device:       st.Device,
		ComputerName: "test-host",
		CreatedAt:    now,
		ExpiresAt:    now + 300,
		Identifier:   []byte("login-ident"),
		NotifyKey:    bytes.Repeat([]byte{0x11}, 16),
		Cookie:       []byte("cookie-val"),
		KeyVersion:   10014,
		LongHost:     "long.weixin.qq.com",
		ShortHost:    "short.weixin.qq.com",
		KeyInfo:      []byte("key-info"),
		Status:       client.LoginPending,
	}
}

func openRecoveryTestStore(t *testing.T) *Store {
	t.Helper()
	creds, err := Open(filepath.Join(t.TempDir(), "creds"), nil)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		_ = creds.Close()
	})
	return creds
}

func TestRecoverSessionNilState(t *testing.T) {
	creds := openRecoveryTestStore(t)
	sess, method, err := RecoverSession(context.Background(), nil, creds, nil, client.AccountOptions{}, "pc", nil)
	if err == nil {
		t.Fatal("RecoverSession(nil state) error = nil, want non-nil")
	}
	if sess != nil || method != "" {
		t.Fatalf("RecoverSession(nil state) = (%v, %q), want (nil, \"\")", sess, method)
	}
}

func TestRecoverSessionStage1AutoAuthSuccess(t *testing.T) {
	creds := openRecoveryTestStore(t)
	initial := recoveryTestState(t, true)
	updated := cloneTestState(initial)
	updated.UIN = initial.UIN + 100
	updated.AutoAuthKey = bytes.Repeat([]byte{0x99}, 32)
	wantSessionKey := append([]byte(nil), updated.SessionKey...)
	wantAutoAuth := append([]byte(nil), updated.AutoAuthKey...)

	login := &fakeRecoveryLogin{
		renewFn: func(_ context.Context, st *client.AccountState, computerName string) (*client.AccountState, error) {
			if computerName != "workstation" {
				t.Fatalf("computerName = %q, want workstation", computerName)
			}
			if st != initial {
				t.Fatalf("RenewSession received unexpected state pointer")
			}
			return cloneTestState(updated), nil
		},
	}

	var events []RecoveryEvent
	sess, method, err := recoverSession(
		context.Background(),
		recoveryHooks{login: login, pollDelay: time.Millisecond},
		creds,
		initial,
		client.AccountOptions{},
		"workstation",
		func(ev RecoveryEvent) { events = append(events, ev) },
	)
	if err != nil {
		t.Fatalf("recoverSession() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	if method != "auto-auth" {
		t.Fatalf("method = %q, want auto-auth", method)
	}
	if login.renewCalls != 1 || login.startSavedCalls != 0 {
		t.Fatalf("calls = renew:%d saved:%d, want renew:1 saved:0", login.renewCalls, login.startSavedCalls)
	}
	// Stage 1 should zero the input state's secrets after success.
	for _, b := range initial.SessionKey {
		if b != 0 {
			t.Fatal("initial SessionKey was not zeroed after Stage 1 auto-auth")
		}
	}
	loaded, err := creds.Load(context.Background())
	if err != nil {
		t.Fatalf("creds.Load(context.Background()) error = %v", err)
	}
	if loaded.UIN != updated.UIN || !bytes.Equal(loaded.SessionKey, wantSessionKey) || !bytes.Equal(loaded.AutoAuthKey, wantAutoAuth) {
		t.Fatalf("persisted state mismatch: got UIN=%d, want %d", loaded.UIN, updated.UIN)
	}
	if len(events) == 0 || events[0].Stage != "auto-auth" {
		t.Fatalf("events = %+v, want initial auto-auth event", events)
	}
}

func TestRecoverSessionStage2SessionFallback(t *testing.T) {
	t.Run("after RenewSession error", func(t *testing.T) {
		creds := openRecoveryTestStore(t)
		initial := recoveryTestState(t, true)
		checked := cloneTestState(initial)
		checked.UIN = initial.UIN + 7

		login := &fakeRecoveryLogin{
			renewFn: func(context.Context, *client.AccountState, string) (*client.AccountState, error) {
				return nil, errors.New("auto-auth expired")
			},
		}

		var events []RecoveryEvent
		sess, method, err := recoverSession(
			context.Background(),
			recoveryHooks{
				login: login,
				check: func(_ context.Context, st *client.AccountState, _ client.AccountOptions) (*client.AccountState, error) {
					return cloneTestState(checked), nil
				},
				pollDelay: time.Millisecond,
			},
			creds,
			initial,
			client.AccountOptions{},
			"pc",
			func(ev RecoveryEvent) { events = append(events, ev) },
		)
		if err != nil {
			t.Fatalf("recoverSession() error = %v", err)
		}
		defer func() { _ = sess.Close() }()

		if method != "session" {
			t.Fatalf("method = %q, want session", method)
		}
		if login.renewCalls != 1 || login.startSavedCalls != 0 {
			t.Fatalf("calls = renew:%d saved:%d, want renew:1 saved:0", login.renewCalls, login.startSavedCalls)
		}
		loaded, err := creds.Load(context.Background())
		if err != nil {
			t.Fatalf("creds.Load(context.Background()) error = %v", err)
		}
		if loaded.UIN != checked.UIN {
			t.Fatalf("loaded UIN = %d, want %d", loaded.UIN, checked.UIN)
		}
		var sawAutoAuthErr bool
		for _, ev := range events {
			if ev.Stage == "auto-auth" && ev.Err != nil {
				sawAutoAuthErr = true
			}
		}
		if !sawAutoAuthErr {
			t.Fatalf("expected auto-auth failure event, got %+v", events)
		}
	})

	t.Run("with empty AutoAuthKey skips stage 1", func(t *testing.T) {
		creds := openRecoveryTestStore(t)
		initial := recoveryTestState(t, false)
		checked := cloneTestState(initial)
		checked.UIN = initial.UIN + 9

		login := &fakeRecoveryLogin{}
		sess, method, err := recoverSession(
			context.Background(),
			recoveryHooks{
				login: login,
				check: func(_ context.Context, _ *client.AccountState, _ client.AccountOptions) (*client.AccountState, error) {
					return cloneTestState(checked), nil
				},
				pollDelay: time.Millisecond,
			},
			creds,
			initial,
			client.AccountOptions{},
			"pc",
			nil,
		)
		if err != nil {
			t.Fatalf("recoverSession() error = %v", err)
		}
		defer func() { _ = sess.Close() }()

		if method != "session" {
			t.Fatalf("method = %q, want session", method)
		}
		if login.renewCalls != 0 {
			t.Fatalf("renewCalls = %d, want 0 when AutoAuthKey is empty", login.renewCalls)
		}
	})
}

func TestRecoverSessionStage3SavedDeviceLoginSuccess(t *testing.T) {
	creds := openRecoveryTestStore(t)
	initial := recoveryTestState(t, true)
	completed := cloneTestState(initial)
	completed.UIN = initial.UIN + 42

	polls := []client.LoginStatus{
		client.LoginPending,
		client.LoginScanned,
		client.LoginScanned,
		client.LoginApproved,
	}
	pollIdx := 0

	login := &fakeRecoveryLogin{
		renewFn: func(context.Context, *client.AccountState, string) (*client.AccountState, error) {
			return nil, errors.New("renew failed")
		},
		startSavedFn: func(_ context.Context, st *client.AccountState, computerName string) (*client.LoginAttempt, error) {
			if computerName != "laptop" {
				t.Fatalf("computerName = %q, want laptop", computerName)
			}
			return recoveryTestAttempt(t, st), nil
		},
		pollFn: func(_ context.Context, attempt *client.LoginAttempt) (client.LoginStatus, error) {
			if pollIdx >= len(polls) {
				return client.LoginApproved, nil
			}
			status := polls[pollIdx]
			pollIdx++
			attempt.Status = status
			return status, nil
		},
		completeFn: func(context.Context, *client.LoginAttempt) (*client.AccountState, error) {
			return cloneTestState(completed), nil
		},
	}

	var events []RecoveryEvent
	sess, method, err := recoverSession(
		context.Background(),
		recoveryHooks{
			login: login,
			check: func(context.Context, *client.AccountState, client.AccountOptions) (*client.AccountState, error) {
				return nil, errors.New("session check failed")
			},
			pollDelay: time.Millisecond,
		},
		creds,
		initial,
		client.AccountOptions{},
		"laptop",
		func(ev RecoveryEvent) { events = append(events, ev) },
	)
	if err != nil {
		t.Fatalf("recoverSession() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	if method != "saved-device" {
		t.Fatalf("method = %q, want saved-device", method)
	}
	if login.startSavedCalls != 1 || login.pollCalls != 4 || login.completeCalls != 1 {
		t.Fatalf("unexpected calls start=%d poll=%d complete=%d", login.startSavedCalls, login.pollCalls, login.completeCalls)
	}

	scannedCount := 0
	for _, ev := range events {
		if ev.Stage == "saved-device" && ev.Message == "phone approval in progress" {
			scannedCount++
		}
	}
	if scannedCount != 1 {
		t.Fatalf("scanned event count = %d, want 1 (deduplicated): events=%+v", scannedCount, events)
	}

	loaded, err := creds.Load(context.Background())
	if err != nil {
		t.Fatalf("creds.Load(context.Background()) error = %v", err)
	}
	if loaded.UIN != completed.UIN {
		t.Fatalf("loaded UIN = %d, want %d", loaded.UIN, completed.UIN)
	}
}

func TestSavedDeviceLoginFailures(t *testing.T) {
	baseState := recoveryTestState(t, false)

	t.Run("StartSavedDeviceLogin error", func(t *testing.T) {
		login := &fakeRecoveryLogin{
			startSavedFn: func(context.Context, *client.AccountState, string) (*client.LoginAttempt, error) {
				return nil, errors.New("start failed")
			},
		}
		_, err := savedDeviceLogin(context.Background(), login, baseState, "pc", time.Millisecond, nil)
		if err == nil || !strings.Contains(err.Error(), "start failed") {
			t.Fatalf("err = %v, want start failed", err)
		}
	})

	t.Run("PollLogin error", func(t *testing.T) {
		login := &fakeRecoveryLogin{
			startSavedFn: func(context.Context, *client.AccountState, string) (*client.LoginAttempt, error) {
				return recoveryTestAttempt(t, baseState), nil
			},
			pollFn: func(context.Context, *client.LoginAttempt) (client.LoginStatus, error) {
				return client.LoginPending, errors.New("poll failed")
			},
		}
		_, err := savedDeviceLogin(context.Background(), login, baseState, "pc", time.Millisecond, nil)
		if err == nil || !strings.Contains(err.Error(), "poll failed") {
			t.Fatalf("err = %v, want poll failed", err)
		}
	})

	t.Run("CompleteLogin error", func(t *testing.T) {
		login := &fakeRecoveryLogin{
			startSavedFn: func(context.Context, *client.AccountState, string) (*client.LoginAttempt, error) {
				return recoveryTestAttempt(t, baseState), nil
			},
			pollFn: func(_ context.Context, attempt *client.LoginAttempt) (client.LoginStatus, error) {
				attempt.Status = client.LoginApproved
				return client.LoginApproved, nil
			},
			completeFn: func(context.Context, *client.LoginAttempt) (*client.AccountState, error) {
				return nil, errors.New("complete failed")
			},
		}
		_, err := savedDeviceLogin(context.Background(), login, baseState, "pc", time.Millisecond, nil)
		if err == nil || !strings.Contains(err.Error(), "complete failed") {
			t.Fatalf("err = %v, want complete failed", err)
		}
	})

	for _, terminal := range []client.LoginStatus{client.LoginRejected, client.LoginExpired} {
		terminal := terminal
		t.Run("terminal status "+terminal.String(), func(t *testing.T) {
			login := &fakeRecoveryLogin{
				startSavedFn: func(context.Context, *client.AccountState, string) (*client.LoginAttempt, error) {
					return recoveryTestAttempt(t, baseState), nil
				},
				pollFn: func(_ context.Context, attempt *client.LoginAttempt) (client.LoginStatus, error) {
					attempt.Status = terminal
					return terminal, nil
				},
			}
			_, err := savedDeviceLogin(context.Background(), login, baseState, "pc", time.Millisecond, nil)
			if err == nil {
				t.Fatalf("expected error for terminal status %s", terminal)
			}
		})
	}

	t.Run("context canceled during poll backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(5*time.Millisecond, cancel)
		login := &fakeRecoveryLogin{
			startSavedFn: func(context.Context, *client.AccountState, string) (*client.LoginAttempt, error) {
				return recoveryTestAttempt(t, baseState), nil
			},
			pollFn: func(context.Context, *client.LoginAttempt) (client.LoginStatus, error) {
				return client.LoginPending, nil
			},
		}
		_, err := savedDeviceLogin(ctx, login, baseState, "pc", time.Hour, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestRecoverSessionAllStagesFailReturnsMultiError(t *testing.T) {
	creds := openRecoveryTestStore(t)
	initial := recoveryTestState(t, true)
	errStage1 := errors.New("stage1 auto-auth failed")
	errStage2 := errors.New("stage2 session failed")
	errStage3 := errors.New("stage3 saved-device failed")

	login := &fakeRecoveryLogin{
		renewFn: func(context.Context, *client.AccountState, string) (*client.AccountState, error) {
			return nil, errStage1
		},
		startSavedFn: func(context.Context, *client.AccountState, string) (*client.LoginAttempt, error) {
			return nil, errStage3
		},
	}

	sess, method, err := recoverSession(
		context.Background(),
		recoveryHooks{
			login: login,
			check: func(context.Context, *client.AccountState, client.AccountOptions) (*client.AccountState, error) {
				return nil, errStage2
			},
			pollDelay: time.Millisecond,
		},
		creds,
		initial,
		client.AccountOptions{},
		"pc",
		nil,
	)
	if err == nil {
		t.Fatal("recoverSession() error = nil, want multiError")
	}
	if sess != nil || method != "" {
		t.Fatalf("recoverSession() = (%v, %q), want (nil, \"\")", sess, method)
	}

	var multi multiError
	if !errors.As(err, &multi) {
		t.Fatalf("error %T is not multiError", err)
	}
	unwrapped := multi.Unwrap()
	if len(unwrapped) != 3 {
		t.Fatalf("len(Unwrap()) = %d, want 3", len(unwrapped))
	}
	msg := err.Error()
	for _, want := range []string{"stage1 auto-auth failed", "stage2 session failed", "stage3 saved-device failed"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("multiError.Error() = %q, missing %q", msg, want)
		}
	}
}

func TestCredentialJoinErrors(t *testing.T) {
	if got := joinErrors(nil); got != nil {
		t.Fatalf("joinErrors(nil) = %v, want nil", got)
	}
	e1 := errors.New("first")
	if got := joinErrors([]error{nil, e1, nil}); !errors.Is(got, e1) || got.Error() != "first" {
		t.Fatalf("joinErrors(single) = %v, want %v", got, e1)
	}
	e2 := errors.New("second")
	joined := joinErrors([]error{nil, e1, nil, e2})
	if joined == nil {
		t.Fatal("joinErrors(two) = nil")
	}
	var m multiError
	if !errors.As(joined, &m) || len(m.Unwrap()) != 2 {
		t.Fatalf("joined = %T (%v), want 2-element multiError", joined, joined)
	}
	if !strings.Contains(joined.Error(), "first\nsecond") {
		t.Fatalf("joined.Error() = %q, want first\\nsecond", joined.Error())
	}
}

func TestCheckSessionOfflineAndFileSyncStore(t *testing.T) {
	st := recoveryTestState(t, false)
	syncKey := st.DatabasePassword
	if len(syncKey) != 32 {
		syncKey = bytes.Repeat([]byte{0x33}, 32)
	}
	syncStore, err := client.NewFileSyncStore(filepath.Join(t.TempDir(), "sync"), syncKey)
	if err != nil {
		t.Fatalf("NewFileSyncStore() error = %v", err)
	}
	dialErr := errors.New("dial blocked in test")
	opts := client.AccountOptions{
		SyncStore: syncStore,
		ClientOptions: client.ClientOptions{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, dialErr
			},
		},
	}

	got, err := checkSession(context.Background(), st, opts)
	if err == nil {
		t.Fatal("checkSession() offline error = nil, want failure")
	}
	if got != nil {
		t.Fatalf("checkSession() offline state = %v, want nil", got)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err = checkSession(canceledCtx, st, opts)
	if err == nil {
		t.Fatal("checkSession(canceled) error = nil, want failure")
	}
	if got != nil {
		t.Fatalf("checkSession(canceled) state = %v, want nil", got)
	}
}

func TestPersistAndOpenSessionNilStore(t *testing.T) {
	st := recoveryTestState(t, false)
	sess, err := PersistAndOpenSession(nil, st, client.AccountOptions{})
	if err != nil {
		t.Fatalf("PersistAndOpenSession(nil, ...) error = %v", err)
	}
	if sess == nil {
		t.Fatal("PersistAndOpenSession(nil, ...) returned nil session")
	}
	_ = sess.Close()
}
