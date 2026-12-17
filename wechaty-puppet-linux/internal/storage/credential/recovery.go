package credential

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/client"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
)

const savedDevicePollDelay = 2 * time.Second

// RecoveryEvent reports non-secret session recovery milestones.
type RecoveryEvent struct {
	Stage   string // "auto-auth", "session", "saved-device", "qr"
	Message string
	Err     error
}

type loginDriver interface {
	RenewSession(ctx context.Context, state *client.AccountState, computerName string) (*client.AccountState, error)
	StartSavedDeviceLogin(ctx context.Context, state *client.AccountState, computerName string) (*client.LoginAttempt, error)
	PollLogin(ctx context.Context, attempt *client.LoginAttempt) (client.LoginStatus, error)
	CompleteLogin(ctx context.Context, attempt *client.LoginAttempt) (*client.AccountState, error)
}

type recoveryHooks struct {
	login     loginDriver
	check     func(ctx context.Context, state *client.AccountState, options client.AccountOptions) (*client.AccountState, error)
	pollDelay time.Duration
}

// RecoverSession tries, in order:
//  1. Saved-token AutoAuth (RenewSession),
//  2. Direct authenticated NewSync session check (without advancing the cursor),
//  3. Saved-device login (CGI 654) with phone approval.
//
// It never initiates a QR fallback itself. The supplied state is zeroed before return.
func RecoverSession(
	ctx context.Context,
	loginClient *client.LoginClient,
	creds *Store,
	state *client.AccountState,
	options client.AccountOptions,
	computerName string,
	onEvent func(RecoveryEvent),
) (driver.AccountSession, string, error) {
	var login loginDriver
	if loginClient != nil {
		login = loginClient
	}
	return recoverSession(ctx, recoveryHooks{
		login:     login,
		check:     checkSession,
		pollDelay: savedDevicePollDelay,
	}, creds, state, options, computerName, onEvent)
}

func recoverSession(
	ctx context.Context,
	hooks recoveryHooks,
	creds *Store,
	state *client.AccountState,
	options client.AccountOptions,
	computerName string,
	onEvent func(RecoveryEvent),
) (driver.AccountSession, string, error) {
	if state == nil {
		return nil, "", errors.New("credential: nil account state")
	}
	defer state.Zero()
	if hooks.check == nil {
		hooks.check = checkSession
	}
	if hooks.pollDelay <= 0 {
		hooks.pollDelay = savedDevicePollDelay
	}
	emit := func(stage, msg string, err error) {
		if onEvent != nil {
			onEvent(RecoveryEvent{Stage: stage, Message: msg, Err: err})
		}
	}
	var errs []error

	if len(state.AutoAuthKey) != 0 && hooks.login != nil {
		renewed, err := hooks.login.RenewSession(ctx, state, computerName)
		if err == nil {
			session, err := PersistAndOpenSession(creds, renewed, options)
			if err == nil {
				emit("auto-auth", "session renewed via auto-auth", nil)
				return session, "auto-auth", nil
			}
			errs = append(errs, fmt.Errorf("auto-auth session: %w", err))
			emit("auto-auth", "auto-auth session open failed", err)
		} else {
			errs = append(errs, fmt.Errorf("auto-auth: %w", err))
			emit("auto-auth", "auto-auth failed", err)
		}
	}

	refreshed, err := hooks.check(ctx, state, options)
	if err == nil {
		session, err := PersistAndOpenSession(creds, refreshed, options)
		if err == nil {
			emit("session", "existing session verified", nil)
			return session, "session", nil
		}
		errs = append(errs, fmt.Errorf("session: %w", err))
		emit("session", "verified session open failed", err)
	} else {
		errs = append(errs, fmt.Errorf("session: %w", err))
		emit("session", "direct session check failed", err)
	}

	if len(state.AutoAuthKey) != 0 && hooks.login != nil {
		next, err := savedDeviceLogin(ctx, hooks.login, state, computerName, hooks.pollDelay, emit)
		if err == nil {
			session, err := PersistAndOpenSession(creds, next, options)
			if err == nil {
				emit("saved-device", "saved-device login approved", nil)
				return session, "saved-device", nil
			}
			errs = append(errs, fmt.Errorf("saved-device session: %w", err))
			emit("saved-device", "saved-device session open failed", err)
		} else {
			errs = append(errs, fmt.Errorf("saved-device: %w", err))
			emit("saved-device", "saved-device login failed", err)
		}
	}
	return nil, "", joinErrors(errs)
}

type multiError []error

func (m multiError) Error() string {
	parts := make([]string, len(m))
	for i, err := range m {
		parts[i] = err.Error()
	}
	return strings.Join(parts, "\n")
}

func (m multiError) Unwrap() []error {
	return []error(m)
}

func joinErrors(errs []error) error {
	var nonNil []error
	for _, err := range errs {
		if err != nil {
			nonNil = append(nonNil, err)
		}
	}
	switch len(nonNil) {
	case 0:
		return nil
	case 1:
		return nonNil[0]
	default:
		return multiError(nonNil)
	}
}

// PersistAndOpenSession saves state into creds (if non-nil), opens a
// driver.AccountSession, and zeroes state before returning.
func PersistAndOpenSession(creds *Store, state *client.AccountState, options client.AccountOptions) (driver.AccountSession, error) {
	if state == nil {
		return nil, errors.New("credential: no account state")
	}
	defer state.Zero()
	if creds != nil {
		saveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = creds.Save(saveCtx, state)
		cancel()
	}
	return client.NewSession(state, options)
}

func checkSession(ctx context.Context, state *client.AccountState, options client.AccountOptions) (*client.AccountState, error) {
	ac, err := client.NewAccountClient(state, options)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ac.Close() }()
	cursor, err := ac.LoadSyncCursor(ctx)
	if err != nil {
		return nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := ac.Sync(checkCtx, cursor); err != nil {
		return nil, err
	}
	return ac.ExportState(), nil
}

func savedDeviceLogin(
	ctx context.Context,
	login loginDriver,
	state *client.AccountState,
	computerName string,
	pollDelay time.Duration,
	emit func(stage, msg string, err error),
) (*client.AccountState, error) {
	attempt, err := login.StartSavedDeviceLogin(ctx, state, computerName)
	if err != nil {
		return nil, err
	}
	defer attempt.Zero()
	if emit == nil {
		emit = func(string, string, error) {}
	}
	emit("saved-device", "confirm saved-device login on phone", nil)
	last := client.LoginPending
	if pollDelay <= 0 {
		pollDelay = savedDevicePollDelay
	}
	ticker := time.NewTicker(pollDelay)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
		status, err := login.PollLogin(ctx, attempt)
		if err != nil {
			return nil, err
		}
		switch status {
		case client.LoginScanned:
			if last != client.LoginScanned {
				emit("saved-device", "phone approval in progress", nil)
			}
		case client.LoginApproved:
			next, err := login.CompleteLogin(ctx, attempt)
			if err != nil {
				return nil, err
			}
			return next, nil
		case client.LoginExpired, client.LoginCancelled, client.LoginRejected, client.LoginCompleted:
			return nil, fmt.Errorf("saved-device login ended with status %s", status)
		}
		last = status
	}
}
