// Package puppetlinux implements a pure-Go go-wechaty IPuppetAbstract for
// the native Linux WeChat protocol.
//
// It wires a native MMTLS/CDN client, optional AES-256-GCM encrypted
// credential and sync-cursor persistence, online contact/room inventory
// caching, and multi-stage session recovery into a standard go-wechaty puppet
// without requiring CGO or an external gRPC gateway.
package puppetlinux

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	wechatyPuppet "github.com/wechaty/go-wechaty/wechaty-puppet"
	"github.com/wechaty/go-wechaty/wechaty-puppet/filebox"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/client"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/storage/credential"
	runtimestore "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/storage/runtime"
	internalstore "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/store"
)

type syncReadySignal struct {
	once sync.Once
	ch   chan struct{}
}

func newSyncReadySignal() *syncReadySignal {
	return &syncReadySignal{ch: make(chan struct{})}
}

func (s *syncReadySignal) close() {
	if s != nil {
		s.once.Do(func() { close(s.ch) })
	}
}

// PuppetLinux is a go-wechaty IPuppetAbstract backed by the pure-Go native
// Linux WeChat protocol client.
type PuppetLinux struct {
	// syncSeq must remain the first field to guarantee 64-bit alignment for
	// sync/atomic operations on 32-bit architectures.
	syncSeq uint64

	*wechatyPuppet.Puppet

	opts                 Options
	login                driver.LoginService
	profile              model.ProfileReader
	runtimeStore         driver.RuntimeStateStore
	requireExternalLogin bool

	session      driver.AccountSession
	sessionOwned bool
	syncCancel   context.CancelFunc
	syncDone     chan struct{}
	syncReady    *syncReadySignal
	store        *messageStore
	outboxMedia  *outboxMediaStore
	mediaCache   *downloadedMediaCache

	friendMu               sync.Mutex
	friendRequests         map[string]incomingFriendRequest
	friendRequestByContact map[string]string
	overlay                *mutationOverlay
	observed               *observedRegistry
	inventory              *onlineInventory
	outboxRecall           *outboxRecallStore

	mu      sync.Mutex
	started bool
	cancel  context.CancelFunc
	done    chan struct{}

	recoveryMethod string

	managedMu    sync.Mutex
	closed       bool
	creds        *credential.Store
	cursorStore  *client.FileSyncStore
	ownedSession driver.AccountSession
}

var _ wechatyPuppet.IPuppetAbstract = (*PuppetLinux)(nil)

// NewPuppetLinux constructs a PuppetLinux using context.Background() for any
// initial credential recovery. Call Close when shutting down.
func NewPuppetLinux(opts Options) (*PuppetLinux, error) {
	return NewPuppetLinuxWithContext(context.Background(), opts)
}

// NewPuppetLinuxWithContext constructs a PuppetLinux with optional encrypted
// credential persistence, automatic session recovery, and runtime inventory
// caching. Call Close when shutting down.
func NewPuppetLinuxWithContext(ctx context.Context, opts Options) (*PuppetLinux, error) {
	return newPuppetLinuxWithContext(ctx, opts, driverConfig{})
}

func newPuppetLinuxWithContext(ctx context.Context, opts Options, cfg driverConfig) (*PuppetLinux, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.ComputerName == "" {
		opts.ComputerName = defaultComputerName
	}
	if opts.DeviceType == "" {
		opts.DeviceType = defaultDeviceType
	}
	if opts.RecoveryTimeout <= 0 {
		opts.RecoveryTimeout = defaultRecoveryTimeout
	}

	var (
		creds        *credential.Store
		cursorStore  *client.FileSyncStore
		runtimeStore = cfg.runtimeStore
		stateDirAbs  string
		err          error
	)
	cleanup := func() {
		if cursorStore != nil {
			_ = cursorStore.Close()
		}
		if creds != nil {
			_ = creds.Close()
		}
	}

	if !opts.DisablePersistence {
		var keyProvider credential.KeyProvider
		if opts.KeyProvider != nil {
			keyProvider = opts.KeyProvider
		}
		if opts.StateDir != "" {
			stateDirAbs, err = filepath.Abs(opts.StateDir)
			if err != nil {
				return nil, fmt.Errorf("wechaty-puppet-linux: resolve state dir: %w", err)
			}
			creds, err = credential.Open(stateDirAbs, keyProvider)
			if err != nil {
				return nil, fmt.Errorf("wechaty-puppet-linux: open credential store: %w", err)
			}
			key := creds.Key()
			cursorStore, err = client.NewFileSyncStore(stateDirAbs, key)
			for i := range key {
				key[i] = 0
			}
			if err != nil {
				cleanup()
				return nil, fmt.Errorf("wechaty-puppet-linux: open sync cursor store: %w", err)
			}
		} else if opts.Store != nil && keyProvider != nil {
			creds, err = credential.OpenStore(opts.Store, keyProvider)
			if err != nil {
				return nil, fmt.Errorf("wechaty-puppet-linux: open custom credential store: %w", err)
			}
		}

		if runtimeStore == nil {
			var kv internalstore.Store
			if opts.Store != nil {
				kv = opts.Store
			} else if stateDirAbs != "" {
				local, err := internalstore.NewLocalStore(filepath.Join(stateDirAbs, "runtime"))
				if err != nil {
					cleanup()
					return nil, fmt.Errorf("wechaty-puppet-linux: open runtime local store: %w", err)
				}
				kv = local
			}
			if kv != nil {
				runtimeStore, err = runtimestore.New(kv)
				if err != nil {
					cleanup()
					return nil, fmt.Errorf("wechaty-puppet-linux: init runtime store: %w", err)
				}
			}
		}
	}

	cfg.runtimeStore = runtimeStore

	accountOpts := client.AccountOptions{
		ClientOptions: client.ClientOptions{
			LongHost:       opts.Transport.LongHost,
			ShortHost:      opts.Transport.ShortHost,
			Timeout:        opts.Transport.Timeout,
			ReceiveBudget:  opts.Transport.ReceiveBudget,
			DialContext:    opts.Transport.DialContext,
			HTTPClient:     opts.Transport.HTTPClient,
			EnableLANLogin: opts.Transport.EnableLANLogin,
		},
		SyncStore: cursorStore,
	}

	var (
		recoveredSession driver.AccountSession
		recoveryMethod   = "qr"
	)

	if cfg.account == nil && cfg.login == nil {
		loginClient, err := client.NewLoginClient(accountOpts.ClientOptions)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("wechaty-puppet-linux: create login client: %w", err)
		}
		if creds != nil && !opts.FreshLogin {
			state, loadErr := creds.Load(ctx)
			if loadErr != nil && opts.OnRecoveryEvent != nil {
				opts.OnRecoveryEvent(RecoveryEvent{Stage: "qr", Message: "saved credentials invalid; falling back to QR", Err: loadErr})
			} else if state != nil {
				recCtx, recCancel := context.WithTimeout(ctx, opts.RecoveryTimeout)
				var onEv func(credential.RecoveryEvent)
				if opts.OnRecoveryEvent != nil {
					onEv = func(ev credential.RecoveryEvent) {
						opts.OnRecoveryEvent(RecoveryEvent{Stage: ev.Stage, Message: ev.Message, Err: ev.Err})
					}
				}
				recoverFn := cfg.recoverSession
				if recoverFn == nil {
					recoverFn = credential.RecoverSession
				}
				session, method, recErr := recoverFn(recCtx, loginClient, creds, state, accountOpts, opts.ComputerName, onEv)
				recCancel()
				if recErr == nil {
					recoveredSession = session
					recoveryMethod = method
					cfg.account = session
				} else if opts.OnRecoveryEvent != nil {
					opts.OnRecoveryEvent(RecoveryEvent{Stage: "qr", Message: "recovery failed; falling back to QR", Err: recErr})
				}
			}
		}
		if cfg.account == nil {
			baseLogin, err := client.NewQRLogin(loginClient, opts.DeviceType, accountOpts)
			if err != nil {
				cleanup()
				return nil, fmt.Errorf("wechaty-puppet-linux: create login service: %w", err)
			}
			if creds != nil {
				cfg.login = &captureLogin{
					inner: baseLogin,
					onSession: func(session driver.AccountSession) {
						saveSessionCredentials(creds, session)
					},
				}
			} else {
				cfg.login = baseLogin
			}
		}
	} else if cfg.account != nil {
		recoveryMethod = "external"
	} else if creds != nil && cfg.login != nil {
		cfg.login = &captureLogin{
			inner: cfg.login,
			onSession: func(session driver.AccountSession) {
				saveSessionCredentials(creds, session)
			},
		}
	}

	p, err := newWithDriver(opts, cfg)
	if err != nil {
		if recoveredSession != nil {
			_ = recoveredSession.Close()
		}
		cleanup()
		return nil, err
	}
	p.recoveryMethod = recoveryMethod
	p.creds = creds
	p.cursorStore = cursorStore
	p.ownedSession = recoveredSession
	return p, nil
}

func newWithDriver(opts Options, cfg driverConfig) (*PuppetLinux, error) {
	if opts.ComputerName == "" {
		opts.ComputerName = defaultComputerName
	}
	if opts.PollInterval == 0 {
		opts.PollInterval = 2 * time.Second
	}
	if opts.PollInterval < 0 {
		return nil, errors.New("wechaty-puppet-linux: invalid poll interval")
	}
	if opts.LoginTimeout == 0 {
		opts.LoginTimeout = 300 * time.Second
	}
	if opts.LoginTimeout < 0 {
		return nil, errors.New("wechaty-puppet-linux: invalid login timeout")
	}
	if opts.SyncInterval == 0 {
		opts.SyncInterval = 2 * time.Second
	}
	if opts.SyncInterval < 0 {
		return nil, errors.New("wechaty-puppet-linux: invalid sync interval")
	}
	if opts.SendTimeout == 0 {
		opts.SendTimeout = 30 * time.Second
	}
	if opts.SendTimeout < 0 {
		return nil, errors.New("wechaty-puppet-linux: invalid send timeout")
	}
	if opts.MediaTimeout == 0 {
		opts.MediaTimeout = 5 * time.Minute
	}
	if opts.MediaTimeout < 0 {
		return nil, errors.New("wechaty-puppet-linux: invalid media timeout")
	}
	if opts.LogoutTimeout == 0 {
		opts.LogoutTimeout = 30 * time.Second
	}
	if opts.LogoutTimeout < 0 {
		return nil, errors.New("wechaty-puppet-linux: invalid logout timeout")
	}
	base, err := wechatyPuppet.NewPuppet(wechatyPuppet.Option{})
	if err != nil {
		return nil, err
	}
	p := &PuppetLinux{
		Puppet:                 base,
		opts:                   opts,
		login:                  cfg.login,
		profile:                cfg.profile,
		runtimeStore:           cfg.runtimeStore,
		requireExternalLogin:   cfg.requireExternalLogin,
		session:                cfg.account,
		store:                  newMessageStore(10000),
		outboxMedia:            newOutboxMediaStore(maxOutboxMediaBytes),
		mediaCache:             newDownloadedMediaCache(),
		friendRequests:         make(map[string]incomingFriendRequest),
		friendRequestByContact: make(map[string]string),
		overlay:                newMutationOverlay(),
		observed:               newObservedRegistry(),
		inventory:              newOnlineInventory(),
		outboxRecall:           newOutboxRecallStore(maxOutboxRecalls),
	}
	base.SetPuppetImplementation(p)
	return p, nil
}

func (p *PuppetLinux) nextSyncSeq() uint64 {
	return atomic.AddUint64(&p.syncSeq, 1)
}

// RecoveryMethod reports how the session was established: "auto-auth",
// "session", "saved-device", "qr", or "external".
func (p *PuppetLinux) RecoveryMethod() string {
	if p == nil {
		return ""
	}
	return p.recoveryMethod
}

// WaitInitialSync waits until the startup inventory bootstrap (CGI 851
// InitContacts) and the first NewSync catch-up cycle complete after login, or
// until ctx is canceled. When sync is disabled or no session is active, it
// returns nil immediately.
func (p *PuppetLinux) WaitInitialSync(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	sig := p.syncReady
	p.mu.Unlock()
	if sig == nil {
		return nil
	}
	select {
	case <-sig.ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Start applies a recovered/external account or starts QR login in the
// background. Scan, login, and ready events are emitted asynchronously.
func (p *PuppetLinux) Start() error {
	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return nil
	}
	if p.session != nil {
		id := p.session.OwnUsername()
		if id == "" {
			p.mu.Unlock()
			return errors.New("wechaty-puppet-linux: account session has no username")
		}
		p.started = true
		p.done = nil
		if !p.opts.DisableSync {
			p.syncReady = newSyncReadySignal()
		}
		p.mu.Unlock()
		p.SetID(id)
		p.loadRuntimeState(id)
		p.Emit(schemas.PuppetEventNameLogin, &schemas.EventLoginPayload{ContactId: id})
		p.Emit(schemas.PuppetEventNameReady, &schemas.EventReadyPayload{})
		p.startSync()
		return nil
	}
	if p.requireExternalLogin {
		p.mu.Unlock()
		return errors.New("wechaty-puppet-linux: external login required")
	}
	if p.login == nil {
		p.mu.Unlock()
		return errors.New("wechaty-puppet-linux: login service not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.opts.LoginTimeout)
	p.cancel = cancel
	p.started = true
	p.done = make(chan struct{})
	p.mu.Unlock()
	go p.loginLoop(ctx)
	return nil
}

func (p *PuppetLinux) loginLoop(ctx context.Context) {
	defer close(p.done)
	defer p.cancel()
	attempt, err := p.login.Start(ctx, p.opts.ComputerName)
	if err != nil {
		p.emitError(err)
		return
	}
	defer attempt.Close()
	qrPNG := attempt.Challenge().QRCode
	qr := qrDataURI(qrPNG)
	if p.opts.OnQRCode != nil {
		p.opts.OnQRCode(qrPNG)
	}
	p.emitScan(schemas.ScanStatusWaiting, qr, "wechaty-puppet-linux QR login")
	last := driver.LoginPending
	ticker := time.NewTicker(p.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				p.emitScan(schemas.ScanStatusTimeout, qr, "wechaty-puppet-linux login timed out")
			}
			return
		case <-ticker.C:
		}
		status, err := attempt.Poll(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			p.emitError(err)
			return
		}
		switch status {
		case driver.LoginPending:
			if last != driver.LoginPending {
				p.emitScan(schemas.ScanStatusWaiting, qr, "wechaty-puppet-linux QR login")
			}
		case driver.LoginScanned:
			if last != driver.LoginScanned {
				p.emitScan(schemas.ScanStatusScanned, qr, "wechaty-puppet-linux QR scanned")
			}
		case driver.LoginApproved:
			p.emitScan(schemas.ScanStatusConfirmed, qr, "wechaty-puppet-linux QR confirmed")
			session, err := attempt.Complete(ctx)
			if err != nil {
				p.emitError(err)
				return
			}
			if session == nil {
				p.emitError(errors.New("wechaty-puppet-linux: login returned no account session"))
				return
			}
			id := session.OwnUsername()
			if id == "" {
				_ = session.Close()
				p.emitError(errors.New("wechaty-puppet-linux: account session has no username"))
				return
			}
			p.mu.Lock()
			p.session = session
			p.sessionOwned = true
			p.SetID(id)
			if !p.opts.DisableSync {
				p.syncReady = newSyncReadySignal()
			}
			p.mu.Unlock()
			p.loadRuntimeState(id)
			p.Emit(schemas.PuppetEventNameLogin, &schemas.EventLoginPayload{ContactId: id})
			p.Emit(schemas.PuppetEventNameReady, &schemas.EventReadyPayload{})
			p.startSync()
			return
		case driver.LoginExpired:
			p.emitScan(schemas.ScanStatusTimeout, qr, "wechaty-puppet-linux QR expired")
			return
		case driver.LoginCancelled:
			p.emitScan(schemas.ScanStatusCancel, qr, "wechaty-puppet-linux QR cancelled")
			return
		case driver.LoginRejected:
			p.emitScan(schemas.ScanStatusCancel, qr, "wechaty-puppet-linux QR rejected")
			return
		case driver.LoginCompleted:
			return
		}
		last = status
	}
}

func (p *PuppetLinux) emitScan(status schemas.ScanStatus, qr, data string) {
	p.Emit(schemas.PuppetEventNameScan, &schemas.EventScanPayload{
		Status: status,
		QrCode: qr,
		BaseEventPayload: schemas.BaseEventPayload{
			Data: data,
		},
	})
}

func (p *PuppetLinux) emitError(err error) {
	if err == nil {
		return
	}
	p.Emit(schemas.PuppetEventNameError, &schemas.EventErrorPayload{Data: err.Error()})
}

func qrDataURI(png []byte) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

// Stop cancels any pending login or background sync and clears the in-memory
// account state without submitting a native logout.
func (p *PuppetLinux) Stop() {
	p.shutdown("wechaty-puppet-linux stopped")
}

// Logout clears local state and persisted login credentials, then submits one
// native logout when a session is active. Local state is cleared even when the
// native request fails; the remote error is returned.
func (p *PuppetLinux) Logout() error {
	session, owned := p.detach("wechaty-puppet-linux logout")
	var err error
	if session != nil {
		ctx, cancel := context.WithTimeout(context.Background(), p.opts.LogoutTimeout)
		err = session.Logout(ctx)
		cancel()
	}
	p.managedMu.Lock()
	creds := p.creds
	var closeOwned driver.AccountSession
	if p.ownedSession != nil && session == p.ownedSession {
		closeOwned = p.ownedSession
		p.ownedSession = nil
	}
	p.managedMu.Unlock()
	if owned && session != nil {
		_ = session.Close()
	} else if closeOwned != nil {
		_ = closeOwned.Close()
	}
	if creds != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = creds.Clear(ctx)
		cancel()
	}
	return err
}

// Close stops the puppet, releases any recovered session, closes the sync
// cursor store, and zeroes in-memory encryption keys.
func (p *PuppetLinux) Close() error {
	if p == nil {
		return nil
	}
	p.managedMu.Lock()
	if p.closed {
		p.managedMu.Unlock()
		return nil
	}
	p.closed = true
	session := p.ownedSession
	cursorStore := p.cursorStore
	creds := p.creds
	p.ownedSession = nil
	p.cursorStore = nil
	p.creds = nil
	p.managedMu.Unlock()

	p.Stop()

	var errs []error
	if session != nil {
		if err := session.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if cursorStore != nil {
		if err := cursorStore.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if creds != nil {
		if err := creds.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return joinErrors(errs)
}

func (p *PuppetLinux) shutdown(reason string) {
	session, owned := p.detach(reason)
	if owned && session != nil {
		_ = session.Close()
	}
}

func (p *PuppetLinux) detach(reason string) (driver.AccountSession, bool) {
	p.mu.Lock()
	if !p.started && p.session == nil {
		p.mu.Unlock()
		return nil, false
	}
	p.started = false
	cancel := p.cancel
	done := p.done
	syncCancel := p.syncCancel
	syncDone := p.syncDone
	syncReady := p.syncReady
	p.cancel = nil
	p.syncCancel = nil
	p.syncDone = nil
	p.syncReady = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if syncCancel != nil {
		syncCancel()
	}
	for _, ch := range []chan struct{}{done, syncDone} {
		if ch == nil {
			continue
		}
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
		}
	}
	syncReady.close()
	p.mu.Lock()
	session := p.session
	owned := p.sessionOwned
	id := p.SelfID()
	p.session = nil
	p.sessionOwned = false
	p.mu.Unlock()
	if id != "" {
		p.Emit(schemas.PuppetEventNameLogout, &schemas.EventLogoutPayload{ContactId: id, Data: reason})
	}
	p.mu.Lock()
	p.SetID("")
	p.mu.Unlock()
	p.dirtyLocalCaches(id)
	if p.store != nil {
		p.store.clear()
	}
	p.outboxMedia.clear()
	p.mediaCache.clear()
	p.outboxRecall.clear()
	p.friendMu.Lock()
	p.friendRequests = make(map[string]incomingFriendRequest)
	p.friendRequestByContact = make(map[string]string)
	p.friendMu.Unlock()
	p.overlay.clear()
	p.observed.clear()
	p.inventory.clear()
	return session, owned
}

// Ding emits a dong event with data.
func (p *PuppetLinux) Ding(data string) {
	p.Emit(schemas.PuppetEventNameDong, &schemas.EventDongPayload{Data: data})
}

// MessageImage downloads or reads a message image at the requested quality.
func (p *PuppetLinux) MessageImage(id string, imageType schemas.ImageType) (*filebox.FileBox, error) {
	quality, err := imageQualityFor(imageType)
	if err != nil {
		return nil, err
	}
	if p.store != nil {
		if msg, ok := p.store.get(id); ok && msg.Type == 3 {
			if box, ok := p.outboxFileBox(id); ok {
				return box, nil
			}
		}
	}
	if reader, ok := p.profile.(model.ImageReader); ok {
		messageID, err := model.ParseMessageID(id)
		if err == nil {
			img, err := reader.CachedImage(messageID, quality)
			if err == nil {
				return mediaFileBox(img.Media, "image")
			}
			if !errors.Is(err, model.ErrNotCached) && !errors.Is(err, model.ErrImageQualityUnavailable) {
				return nil, mapProfileErr(err)
			}
		} else if p.store == nil {
			return nil, err
		}
	}
	if box, err := p.downloadImageOnline(id, quality); err == nil {
		return box, nil
	} else if !errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	if _, ok := p.profile.(model.ImageReader); ok {
		if _, err := model.ParseMessageID(id); err != nil {
			return nil, err
		}
		return nil, ErrNotFound
	}
	return nil, ErrUnsupported
}

func imageQualityFor(imageType schemas.ImageType) (model.ImageQuality, error) {
	switch imageType {
	case schemas.ImageTypeUnknown, schemas.ImageTypeHD:
		return model.ImageQualityBest, nil
	case schemas.ImageTypeThumbnail:
		return model.ImageQualityThumbnail, nil
	case schemas.ImageTypeArtwork:
		return model.ImageQualityOriginal, nil
	default:
		return 0, fmt.Errorf("wechaty-puppet-linux: unknown image type %d", imageType)
	}
}

// ContactAlias returns the remark/alias for contactID.
func (p *PuppetLinux) ContactAlias(contactID string) (string, error) {
	if alias, ok := p.overlay.alias(contactID); ok {
		return alias, nil
	}
	if c, ok := p.inventory.contact(contactID); ok && runtimeContactHasRichMetadata(c) {
		return c.Remark, nil
	}
	if p.profile != nil {
		contact, err := p.profile.Contact(contactID)
		if err == nil {
			if contact.Remark == nil {
				return "", nil
			}
			return *contact.Remark, nil
		}
		if !errors.Is(err, model.ErrNotCached) {
			return "", err
		}
	}
	if c, ok := p.hydrateContactOnline(contactID); ok {
		return c.Remark, nil
	}
	if p.profile != nil {
		return "", ErrNotFound
	}
	return "", ErrUnsupported
}

// ContactQRCode returns ErrUnsupported.
func (p *PuppetLinux) ContactQRCode(string) (string, error) { return "", ErrUnsupported }

// SetContactAvatar returns ErrUnsupported.
func (p *PuppetLinux) SetContactAvatar(string, *filebox.FileBox) error { return ErrUnsupported }

// ContactAvatar downloads or reads the avatar for contactID.
func (p *PuppetLinux) ContactAvatar(contactID string) (*filebox.FileBox, error) {
	if cached, ok := p.inventory.avatar(contactID); ok {
		return avatarFileBox(cached)
	}
	if reader, ok := p.profile.(model.AvatarReader); ok {
		avatar, err := reader.Avatar(contactID)
		if err == nil {
			return avatarFileBox(avatar)
		}
		if !errors.Is(err, model.ErrNotCached) {
			return nil, err
		}
	}
	if box, err := p.fetchAvatarOnline(contactID); err == nil {
		return box, nil
	} else if !errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	if _, ok := p.profile.(model.AvatarReader); ok {
		return nil, ErrNotFound
	}
	return nil, ErrUnsupported
}

// ContactRawPayload returns the raw ContactPayload for contactID.
func (p *PuppetLinux) ContactRawPayload(contactID string) (*schemas.ContactPayload, error) {
	alias, hasAlias := p.overlay.alias(contactID)
	isSelf := contactID != "" && contactID == p.SelfID()
	if c, ok := p.inventory.contact(contactID); ok && runtimeContactHasRichMetadata(c) {
		return runtimeContactPayload(c, alias, hasAlias, isSelf), nil
	}
	if p.profile != nil {
		contact, err := p.profile.Contact(contactID)
		if err == nil {
			payload := contactPayload(contact)
			if hasAlias {
				payload.Alias = alias
			}
			return payload, nil
		}
		if !errors.Is(err, model.ErrNotCached) {
			return nil, err
		}
	}
	if c, ok := p.hydrateContactOnline(contactID); ok {
		return runtimeContactPayload(c, alias, hasAlias, isSelf), nil
	}
	if c, ok := p.inventory.contact(contactID); ok {
		return runtimeContactPayload(c, alias, hasAlias, isSelf), nil
	}
	if isSelf {
		payload := &schemas.ContactPayload{
			Id:     contactID,
			Name:   contactID,
			WeiXin: contactID,
			Friend: true,
			Type:   schemas.ContactTypePersonal,
		}
		if hasAlias {
			payload.Alias = alias
		}
		return payload, nil
	}
	if hasAlias {
		return &schemas.ContactPayload{
			Id: contactID, Name: contactID, Alias: alias, WeiXin: contactID,
			Type: contactTypeForID(contactID),
		}, nil
	}
	if observed, ok := p.observed.contact(contactID); ok {
		return observedContactPayload(observed, alias, false), nil
	}
	if p.profile != nil {
		return nil, ErrNotFound
	}
	return nil, ErrUnsupported
}

func contactTypeForID(id string) schemas.ContactType {
	if strings.HasPrefix(id, "gh_") {
		return schemas.ContactTypeOfficial
	}
	return schemas.ContactTypePersonal
}

func observedContactPayload(c observedContact, alias string, isSelf bool) *schemas.ContactPayload {
	name := c.name
	if name == "" {
		name = c.id
	}
	return &schemas.ContactPayload{
		Id:     c.id,
		Name:   name,
		Alias:  alias,
		WeiXin: c.id,
		Friend: isSelf,
		Type:   contactTypeForID(c.id),
	}
}

// ContactList lists known contact IDs from online inventory and observed traffic.
func (p *PuppetLinux) ContactList() ([]string, error) {
	seen := make(map[string]bool)
	var ids []string
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, id := range p.inventory.contactIDs() {
		add(id)
	}
	if p.profile != nil {
		contacts, err := p.profile.Contacts(model.ListQuery{})
		if err != nil {
			return nil, err
		}
		for _, contact := range contacts {
			add(contact.Username)
		}
	}
	if p.profile == nil {
		if self := p.SelfID(); self != "" {
			add(self)
		}
	}
	for _, id := range p.observed.contactIDs() {
		add(id)
	}
	if p.profile == nil && len(ids) == 0 {
		return nil, ErrUnsupported
	}
	return ids, nil
}

func contactName(contact model.Contact) string {
	if contact.Nickname != nil && *contact.Nickname != "" {
		return *contact.Nickname
	}
	return contact.Label
}

func contactPayload(contact model.Contact) *schemas.ContactPayload {
	name := contactName(contact)
	alias := ""
	if contact.Remark != nil {
		alias = *contact.Remark
	}
	weixin := ""
	if contact.Alias != nil {
		weixin = *contact.Alias
	}
	friend := contact.LocalType != nil && *contact.LocalType == 3
	contactType := schemas.ContactTypePersonal
	if strings.HasPrefix(contact.Username, "gh_") {
		contactType = schemas.ContactTypeOfficial
	}
	return &schemas.ContactPayload{
		Id:     contact.Username,
		Name:   name,
		Alias:  alias,
		WeiXin: weixin,
		Friend: friend,
		Type:   contactType,
	}
}

func mapProfileErr(err error) error {
	if errors.Is(err, model.ErrNotCached) {
		return ErrNotFound
	}
	return err
}

// SetContactSelfName returns ErrUnsupported.
func (p *PuppetLinux) SetContactSelfName(string) error { return ErrUnsupported }

// ContactSelfQRCode returns ErrUnsupported.
func (p *PuppetLinux) ContactSelfQRCode() (string, error) { return "", ErrUnsupported }

// SetContactSelfSignature returns ErrUnsupported.
func (p *PuppetLinux) SetContactSelfSignature(string) error { return ErrUnsupported }

// MessageSendMiniProgram returns ErrUnsupported.
func (p *PuppetLinux) MessageSendMiniProgram(string, *schemas.MiniProgramPayload) (string, error) {
	return "", ErrUnsupported
}

// MessageFile downloads or reads the attachment, audio, video, or image of message id.
func (p *PuppetLinux) MessageFile(id string) (*filebox.FileBox, error) {
	if box, ok := p.outboxFileBox(id); ok {
		return box, nil
	}
	if p.profile != nil {
		messageID, err := model.ParseMessageID(id)
		if err == nil {
			message, err := p.profile.Message(messageID)
			if err == nil {
				box, profileErr := p.profileMessageFile(messageID, message)
				if profileErr == nil {
					return box, nil
				}
				if !errors.Is(profileErr, ErrNotFound) {
					return nil, profileErr
				}
			} else if !errors.Is(err, model.ErrNotCached) {
				return nil, mapProfileErr(err)
			}
		} else if p.store == nil {
			return nil, err
		}
	}
	if box, err := p.downloadMessageFileOnline(id); err == nil {
		return box, nil
	} else if !errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	if p.profile != nil {
		if _, err := model.ParseMessageID(id); err != nil {
			return nil, err
		}
		return nil, ErrNotFound
	}
	return nil, ErrUnsupported
}

func (p *PuppetLinux) profileMessageFile(messageID model.MessageID, message model.Message) (*filebox.FileBox, error) {
	switch message.Type {
	case 3:
		reader, ok := p.profile.(model.ImageReader)
		if !ok {
			return nil, ErrUnsupported
		}
		img, err := reader.CachedImage(messageID, model.ImageQualityBest)
		if err != nil {
			return nil, mapProfileErr(err)
		}
		return mediaFileBox(img.Media, "image")
	case 34:
		reader, ok := p.profile.(model.VoiceReader)
		if !ok {
			return nil, ErrUnsupported
		}
		voice, err := reader.CachedVoice(messageID)
		if err != nil {
			return nil, mapProfileErr(err)
		}
		return namedFileBox(voice, "voice.sil")
	case 43:
		reader, ok := p.profile.(model.AttachmentReader)
		if !ok {
			return nil, ErrUnsupported
		}
		video, err := reader.CachedVideo(messageID)
		if err != nil {
			return nil, mapProfileErr(err)
		}
		return namedFileBox(video, "video.bin")
	case 49:
		reader, ok := p.profile.(model.AttachmentReader)
		if !ok {
			return nil, ErrUnsupported
		}
		file, err := reader.CachedFile(messageID)
		if errors.Is(err, model.ErrUnsupportedMedia) {
			return nil, ErrUnsupported
		}
		if err != nil {
			return nil, mapProfileErr(err)
		}
		return namedFileBox(file, "file.bin")
	default:
		return nil, ErrUnsupported
	}
}

// MessageRawPayload returns the raw MessagePayload for message id.
func (p *PuppetLinux) MessageRawPayload(id string) (*schemas.MessagePayload, error) {
	if p.store != nil {
		if message, ok := p.store.get(id); ok {
			return p.messagePayload(message), nil
		}
	}
	if p.profile == nil {
		return nil, ErrUnsupported
	}
	messageID, err := model.ParseMessageID(id)
	if err != nil {
		return nil, err
	}
	message, err := p.profile.Message(messageID)
	if err != nil {
		return nil, mapProfileErr(err)
	}
	return p.messagePayload(message), nil
}

func (p *PuppetLinux) messagePayload(message model.Message) *schemas.MessagePayload {
	text := ""
	if message.Content.Text != nil {
		text = *message.Content.Text
	}
	talker := ""
	if message.Sender != nil {
		talker = *message.Sender
	}
	room := ""
	if message.Peer != nil && isChatroom(*message.Peer) {
		room = *message.Peer
	}
	listener := ""
	if room == "" {
		if message.Outgoing != nil && *message.Outgoing {
			if message.Peer != nil {
				listener = *message.Peer
			}
		} else {
			listener = p.SelfID()
		}
	}
	var mentions []string
	if room != "" {
		mentions = parseMentionIDs(message.Source)
	}
	msgType := mapMessageTypeForMessage(message)
	var refer *schemas.ReferMessagePayload
	if message.Type == 49 && text != "" {
		if replyTitle, ref, ok := parseReferMessage(text); ok {
			refer = ref
			msgType = schemas.MessageTypeText
			if replyTitle != "" {
				text = replyTitle
			}
		}
	}
	return &schemas.MessagePayload{
		MessagePayloadBase: schemas.MessagePayloadBase{
			Id:            message.ID.String(),
			MentionIdList: mentions,
			FileName:      p.messageFileName(message, msgType),
			Text:          text,
			Timestamp:     time.Unix(message.CreateTime, 0),
			Type:          msgType,
			ReferMessage:  refer,
		},
		MessagePayloadRoom: schemas.MessagePayloadRoom{
			TalkerId:   talker,
			RoomId:     room,
			ListenerId: listener,
		},
	}
}

func mapMessageType(value int64) schemas.MessageType {
	switch value {
	case 1:
		return schemas.MessageTypeText
	case 3:
		return schemas.MessageTypeImage
	case 34:
		return schemas.MessageTypeAudio
	case 42:
		return schemas.MessageTypeContact
	case 43:
		return schemas.MessageTypeVideo
	case 47:
		return schemas.MessageTypeEmoticon
	case 48:
		return schemas.MessageTypeLocation
	case 49:
		return schemas.MessageTypeAttachment
	case 10000:
		return schemas.MessageTypeGroupNote
	case 10002:
		return schemas.MessageTypeRecalled
	default:
		return schemas.MessageTypeUnknown
	}
}

// RoomRawPayload returns the raw RoomPayload for chatroom id.
func (p *PuppetLinux) RoomRawPayload(id string) (*schemas.RoomPayload, error) {
	state, hasState := p.overlay.room(id)
	if hasState && state.removed {
		return nil, ErrNotFound
	}
	if hasState && state.created {
		return &schemas.RoomPayload{
			Id:           id,
			Topic:        state.topic,
			MemberIdList: append([]string(nil), state.members...),
			OwnerId:      p.SelfID(),
		}, nil
	}
	if room, ok := p.inventory.room(id); ok && runtimeRoomHasRichMetadata(room) {
		if len(room.MemberIDs) == 0 {
			if hydrated, ok := p.hydrateRoomOnline(id, true, false); ok {
				room = hydrated
			}
		}
		ids, _ := p.roomMemberIDs(id, state, hasState)
		topic := room.Topic
		if hasState && state.hasTopic {
			topic = state.topic
		}
		if topic == "" {
			topic = id
		}
		return &schemas.RoomPayload{
			Id:           room.ID,
			Topic:        topic,
			Avatar:       room.AvatarURL,
			MemberIdList: ids,
			OwnerId:      room.Owner,
			AdminIdList:  append([]string(nil), room.AdminIDs...),
		}, nil
	}
	if p.profile != nil {
		group, err := p.profile.Group(id)
		if err == nil {
			ids, err := p.roomMemberIDs(id, state, hasState)
			if err != nil {
				return nil, err
			}
			owner := ""
			if group.Owner != nil {
				owner = *group.Owner
			}
			topic := group.Label
			if hasState && state.hasTopic {
				topic = state.topic
			}
			return &schemas.RoomPayload{
				Id:           group.Username,
				Topic:        topic,
				MemberIdList: ids,
				OwnerId:      owner,
				AdminIdList:  append([]string(nil), group.AdministratorIDs...),
			}, nil
		}
		if !errors.Is(err, model.ErrNotCached) {
			return nil, err
		}
	}
	if room, ok := p.hydrateRoomOnline(id, true, false); ok {
		ids, _ := p.roomMemberIDs(id, state, hasState)
		topic := room.Topic
		if hasState && state.hasTopic {
			topic = state.topic
		}
		if topic == "" {
			topic = id
		}
		return &schemas.RoomPayload{
			Id:           room.ID,
			Topic:        topic,
			Avatar:       room.AvatarURL,
			MemberIdList: ids,
			OwnerId:      room.Owner,
			AdminIdList:  append([]string(nil), room.AdminIDs...),
		}, nil
	}
	if topic, _, ok := p.observed.room(id); ok {
		if hasState && state.hasTopic {
			topic = state.topic
		}
		ids, _ := p.roomMemberIDs(id, state, hasState)
		return &schemas.RoomPayload{
			Id:           id,
			Topic:        topic,
			MemberIdList: ids,
		}, nil
	}
	if p.profile != nil {
		return nil, ErrNotFound
	}
	return nil, ErrUnsupported
}

// RoomList lists known chatroom IDs from online inventory, local mutations,
// and observed traffic.
func (p *PuppetLinux) RoomList() ([]string, error) {
	created := p.overlay.createdRooms()
	observed := p.observed.roomIDs()
	invRooms := p.inventory.roomIDs()
	seen := make(map[string]bool)
	var ids []string
	add := func(id string) {
		if id == "" || seen[id] || p.overlay.removed(id) {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, id := range invRooms {
		add(id)
	}
	if p.profile != nil {
		groups, err := p.profile.Groups(model.ListQuery{})
		if err != nil {
			return nil, err
		}
		for _, group := range groups {
			add(group.Username)
		}
	}
	sort.Strings(created)
	for _, id := range created {
		add(id)
	}
	for _, id := range observed {
		add(id)
	}
	if p.profile == nil && len(ids) == 0 {
		return nil, ErrUnsupported
	}
	return ids, nil
}

func (p *PuppetLinux) roomMemberIDs(id string, state roomOverlay, hasState bool) ([]string, error) {
	if hasState && state.removed {
		return nil, ErrNotFound
	}
	if hasState && state.created {
		return append([]string(nil), state.members...), nil
	}
	var ids []string
	resolved := false
	if room, ok := p.inventory.room(id); ok && len(room.MemberIDs) > 0 {
		ids = append([]string(nil), room.MemberIDs...)
		resolved = true
	}
	if !resolved && p.profile != nil {
		members, err := p.profile.GroupMembers(id, model.ListQuery{})
		if err == nil {
			ids = make([]string, 0, len(members))
			for _, member := range members {
				ids = append(ids, member.Username)
			}
			resolved = true
		} else if !errors.Is(err, model.ErrNotCached) {
			return nil, err
		}
	}
	if !resolved {
		if room, ok := p.hydrateRoomOnline(id, true, false); ok && len(room.MemberIDs) > 0 {
			ids = append([]string(nil), room.MemberIDs...)
			resolved = true
		}
	}
	if !resolved {
		if _, members, ok := p.observed.room(id); ok {
			ids = append(ids, members...)
			resolved = true
		} else if hasState && len(state.added) > 0 {
			resolved = true
		} else if p.profile != nil {
			return nil, ErrNotFound
		} else {
			return nil, ErrUnsupported
		}
	}
	if hasState {
		present := make(map[string]bool, len(ids))
		for _, member := range ids {
			present[member] = true
		}
		filtered := ids[:0]
		for _, member := range ids {
			if !state.removedMembers[member] {
				filtered = append(filtered, member)
			}
		}
		ids = filtered
		var added []string
		for member := range state.added {
			if !present[member] && !state.removedMembers[member] {
				added = append(added, member)
			}
		}
		sort.Strings(added)
		ids = append(ids, added...)
	}
	return ids, nil
}

// RoomAvatar downloads or reads the avatar for roomID.
func (p *PuppetLinux) RoomAvatar(roomID string) (*filebox.FileBox, error) {
	if cached, ok := p.inventory.avatar(roomID); ok {
		return avatarFileBox(cached)
	}
	if reader, ok := p.profile.(model.AvatarReader); ok {
		avatar, err := reader.Avatar(roomID)
		if err == nil {
			return avatarFileBox(avatar)
		}
		if !errors.Is(err, model.ErrNotCached) {
			return nil, err
		}
	}
	if box, err := p.fetchAvatarOnline(roomID); err == nil {
		return box, nil
	} else if !errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	if _, ok := p.profile.(model.AvatarReader); ok {
		return nil, ErrNotFound
	}
	return nil, ErrUnsupported
}

// RoomTopic returns the topic of roomID.
func (p *PuppetLinux) RoomTopic(roomID string) (string, error) {
	state, hasState := p.overlay.room(roomID)
	if hasState && state.removed {
		return "", ErrNotFound
	}
	if hasState && state.hasTopic {
		return state.topic, nil
	}
	if room, ok := p.inventory.room(roomID); ok && room.Topic != "" {
		return room.Topic, nil
	}
	if p.profile != nil {
		group, err := p.profile.Group(roomID)
		if err == nil {
			return group.Label, nil
		}
		if !errors.Is(err, model.ErrNotCached) {
			return "", err
		}
	}
	if room, ok := p.hydrateRoomOnline(roomID, false, false); ok && room.Topic != "" {
		return room.Topic, nil
	}
	if topic, _, ok := p.observed.room(roomID); ok {
		return topic, nil
	}
	if p.profile != nil {
		return "", ErrNotFound
	}
	return "", ErrUnsupported
}

// RoomMemberList returns the member contact IDs of roomID.
func (p *PuppetLinux) RoomMemberList(roomID string) ([]string, error) {
	state, hasState := p.overlay.room(roomID)
	return p.roomMemberIDs(roomID, state, hasState)
}

// RoomMemberRawPayload returns the raw RoomMemberPayload for contactID in roomID.
func (p *PuppetLinux) RoomMemberRawPayload(roomID, contactID string) (*schemas.RoomMemberPayload, error) {
	state, hasState := p.overlay.room(roomID)
	ids, err := p.roomMemberIDs(roomID, state, hasState)
	if err != nil {
		return nil, err
	}
	found := false
	for _, member := range ids {
		if member == contactID {
			found = true
			break
		}
	}
	if !found {
		return nil, ErrNotFound
	}
	if room, ok := p.inventory.room(roomID); ok && (!hasState || !state.created) {
		for _, member := range room.Members {
			if member.Username == contactID {
				name := member.Nickname
				avatar := ""
				if contact, err := p.ContactRawPayload(contactID); err == nil {
					if name == "" {
						name = contact.Name
					}
					avatar = contact.Avatar
				}
				if name == "" {
					name = contactID
				}
				alias := member.RoomDisplayName
				if alias == "" {
					alias = name
				}
				return &schemas.RoomMemberPayload{
					Id:        member.Username,
					RoomAlias: alias,
					Name:      name,
					Avatar:    avatar,
				}, nil
			}
		}
	}
	if p.profile != nil && (!hasState || !state.created) {
		members, err := p.profile.GroupMembers(roomID, model.ListQuery{})
		if err == nil {
			for _, member := range members {
				if member.Username == contactID {
					alias := member.Label
					if member.RoomDisplayName != nil && *member.RoomDisplayName != "" {
						alias = *member.RoomDisplayName
					}
					return &schemas.RoomMemberPayload{
						Id:        member.Username,
						RoomAlias: alias,
						Name:      contactName(member.Contact),
					}, nil
				}
			}
		} else if !errors.Is(err, model.ErrNotCached) {
			return nil, err
		}
	}
	name := contactID
	avatar := ""
	if contact, err := p.ContactRawPayload(contactID); err == nil {
		name = contact.Name
		avatar = contact.Avatar
	}
	return &schemas.RoomMemberPayload{Id: contactID, Name: name, Avatar: avatar}, nil
}

// RoomAnnounce returns the announcement of roomID.
func (p *PuppetLinux) RoomAnnounce(roomID string) (string, error) {
	state, hasState := p.overlay.room(roomID)
	if hasState && state.removed {
		return "", ErrNotFound
	}
	if hasState && state.hasAnnouncement {
		return state.announcement, nil
	}
	if room, ok := p.inventory.room(roomID); ok && room.HasAnnouncement {
		return room.Announcement, nil
	}
	if p.profile != nil {
		group, err := p.profile.Group(roomID)
		if err == nil {
			if group.Announcement == nil {
				return "", nil
			}
			return *group.Announcement, nil
		}
		if !errors.Is(err, model.ErrNotCached) {
			return "", err
		}
	}
	if room, ok := p.hydrateRoomOnline(roomID, false, true); ok && room.HasAnnouncement {
		return room.Announcement, nil
	}
	if p.profile != nil {
		return "", ErrNotFound
	}
	return "", ErrUnsupported
}

// RoomInvitationAccept returns ErrUnsupported.
func (p *PuppetLinux) RoomInvitationAccept(string) error { return ErrUnsupported }

// RoomInvitationRawPayload returns ErrUnsupported.
func (p *PuppetLinux) RoomInvitationRawPayload(string) (*schemas.RoomInvitationPayload, error) {
	return nil, ErrUnsupported
}

// FriendshipSearchPhone returns ErrUnsupported.
func (p *PuppetLinux) FriendshipSearchPhone(string) (string, error) { return "", ErrUnsupported }

// MessageRawMiniProgramPayload returns ErrUnsupported.
func (p *PuppetLinux) MessageRawMiniProgramPayload(string) (*schemas.MiniProgramPayload, error) {
	return nil, ErrUnsupported
}

func avatarFileBox(avatar model.CachedBytes) (*filebox.FileBox, error) {
	return mediaFileBox(avatar, "avatar")
}

func mediaFileBox(media model.CachedBytes, name string) (*filebox.FileBox, error) {
	extension := ".bin"
	switch media.MediaType {
	case "image/png":
		extension = ".png"
	case "image/jpeg":
		extension = ".jpg"
	case "image/gif":
		extension = ".gif"
	case "image/webp":
		extension = ".webp"
	}
	return fileBoxFromBytes(media, name+extension)
}

func namedFileBox(media model.CachedBytes, fallback string) (*filebox.FileBox, error) {
	options := []filebox.Option{filebox.WithName(safeFileBoxName(media.FileName, fallback))}
	if media.VoiceLengthMillis != nil {
		options = append(options, filebox.WithMetadata(map[string]interface{}{
			"voiceLength": *media.VoiceLengthMillis,
		}))
	}
	return fileBoxWithOptions(media, options...)
}

func fileBoxFromBytes(media model.CachedBytes, name string) (*filebox.FileBox, error) {
	return fileBoxWithOptions(media, filebox.WithName(name))
}

func fileBoxWithOptions(media model.CachedBytes, options ...filebox.Option) (*filebox.FileBox, error) {
	var box *filebox.FileBox
	if len(media.Bytes) == 0 {
		options = append(options, filebox.WithSize(0))
		box = filebox.FromStream(bytes.NewReader(nil), options...)
	} else {
		box = filebox.FromBase64(base64.StdEncoding.EncodeToString(media.Bytes), options...)
	}
	if err := box.Error(); err != nil {
		return nil, err
	}
	return box, nil
}

func safeFileBoxName(name, fallback string) string {
	if name == "" || len(name) > 255 || name == "." || name == ".." ||
		!utf8.ValidString(name) || strings.ContainsAny(name, "/\\\x00") ||
		hasControlRune(name) {
		return fallback
	}
	return name
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

type stateExporter interface {
	ExportState() *client.AccountState
}

func saveSessionCredentials(creds *credential.Store, session driver.AccountSession) {
	if creds == nil || session == nil {
		return
	}
	exporter, ok := session.(stateExporter)
	if !ok {
		return
	}
	state := exporter.ExportState()
	if state == nil {
		return
	}
	defer state.Zero()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = creds.Save(ctx, state)
}

type captureLogin struct {
	inner     driver.LoginService
	onSession func(driver.AccountSession)
}

func (l *captureLogin) Start(ctx context.Context, computerName string) (driver.LoginAttempt, error) {
	attempt, err := l.inner.Start(ctx, computerName)
	if err != nil {
		return nil, err
	}
	return &captureAttempt{inner: attempt, onSession: l.onSession}, nil
}

type captureAttempt struct {
	inner     driver.LoginAttempt
	onSession func(driver.AccountSession)
}

func (a *captureAttempt) Challenge() driver.LoginChallenge { return a.inner.Challenge() }

func (a *captureAttempt) Poll(ctx context.Context) (driver.LoginStatus, error) {
	return a.inner.Poll(ctx)
}

func (a *captureAttempt) Complete(ctx context.Context) (driver.AccountSession, error) {
	session, err := a.inner.Complete(ctx)
	if err != nil {
		return nil, err
	}
	if session != nil && a.onSession != nil {
		a.onSession(session)
	}
	return session, nil
}

func (a *captureAttempt) Close() { a.inner.Close() }
