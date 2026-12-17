package puppetlinux

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"time"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/client"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/model"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/storage/credential"
	internalstore "github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/store"
)

const (
	defaultDeviceType      = "UnifiedPCLinux x86_64"
	defaultComputerName    = "go-wechaty"
	defaultRecoveryTimeout = 90 * time.Second
)

// Store is a backend-neutral object store contract used for encrypted
// credentials and runtime inventory persistence.
type Store interface {
	fs.FS
	fs.StatFS
	fs.ReadDirFS

	OpenContext(ctx context.Context, name string) (fs.File, error)
	Put(ctx context.Context, name string, reader io.Reader, size int64) error
	Delete(ctx context.Context, name string) error
}

// NewMemoryStore constructs an in-memory Store suitable for tests or ephemeral bots.
func NewMemoryStore() Store {
	return internalstore.NewMemoryStore()
}

// NewLocalStore constructs a private (0700/0600) directory-backed Store.
func NewLocalStore(root string) (Store, error) {
	s, err := internalstore.NewLocalStore(root)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// KeyProvider supplies a 32-byte AES-256 key used to encrypt persisted login
// credentials (for example from a KMS or secret manager).
type KeyProvider interface {
	Key() ([]byte, error)
}

// StaticKeyProvider returns a fixed 32-byte AES-256 encryption key.
type StaticKeyProvider []byte

// Key returns a copy of the configured 32-byte key.
func (k StaticKeyProvider) Key() ([]byte, error) {
	if len(k) != 32 {
		return nil, fmt.Errorf("wechaty-puppet-linux: invalid static key length %d (want 32)", len(k))
	}
	return append([]byte(nil), k...), nil
}

// VoiceTranscoder optionally converts non-SILK audio files (for example
// WAV/MP3/OGG via an external codec or ffmpeg) into a WeChat-compatible SILK
// v3 byte stream while keeping default builds pure Go (CGO_ENABLED=0).
type VoiceTranscoder interface {
	EncodeSILK(ctx context.Context, fileName string, data []byte) (silkBytes []byte, durationMS uint32, err error)
}

// RecoveryEvent reports non-secret session recovery milestones.
type RecoveryEvent struct {
	Stage   string // "auto-auth", "session", "saved-device", "qr"
	Message string
	Err     error
}

// TransportOptions optionally customizes native MMTLS transport parameters.
type TransportOptions struct {
	LongHost       string
	ShortHost      string
	Timeout        time.Duration
	ReceiveBudget  int
	DialContext    func(ctx context.Context, network, address string) (net.Conn, error)
	HTTPClient     *http.Client
	EnableLANLogin bool
}

// Options configures a PuppetLinux instance created by NewPuppetLinux or
// NewPuppetLinuxWithContext.
type Options struct {
	// StateDir is the private (0700) directory where encrypted credentials,
	// NewSync cursors, and online contact/room snapshots are persisted.
	// Leave empty (with Store == nil) to run purely in memory.
	StateDir string
	// Store optionally supplies a custom Store backend for credentials (when
	// KeyProvider is set) and runtime inventory state.
	Store Store
	// KeyProvider optionally supplies the 32-byte AES-256 encryption key.
	// When nil and StateDir is set, a local 0600 key file is created at
	// <StateDir>/ticket.key.
	KeyProvider KeyProvider
	// ComputerName is displayed during login approval (default "go-wechaty").
	ComputerName string
	// DeviceType is the native device profile string (default "UnifiedPCLinux x86_64").
	DeviceType string
	// FreshLogin ignores any persisted login ticket and forces QR login.
	FreshLogin bool
	// DisablePersistence disables ticket, sync cursor, and runtime inventory storage.
	DisablePersistence bool
	// RecoveryTimeout bounds automatic session recovery (default 90s).
	RecoveryTimeout time.Duration
	// Transport optionally customizes MMTLS transport endpoints and timeouts.
	Transport TransportOptions
	// OnRecoveryEvent receives non-secret session recovery lifecycle updates.
	OnRecoveryEvent func(RecoveryEvent)

	// DisableBootstrap skips startup InitContacts pagination when true.
	DisableBootstrap bool
	// DisableSync disables the background NewSync poller.
	DisableSync bool
	// PollInterval is the QR login poll interval (default 2s).
	PollInterval time.Duration
	// LoginTimeout bounds QR login (default 300s).
	LoginTimeout time.Duration
	// SyncInterval is the NewSync poll interval (default 2s).
	SyncInterval time.Duration
	// HeartbeatInterval bounds periodic heartbeat events emitted by the sync
	// runtime (default 60s).
	HeartbeatInterval time.Duration
	// SendTimeout bounds one message send, recall, room mutation, friend request
	// or contact mutation (default 30s). File sends use MediaTimeout instead.
	SendTimeout time.Duration
	// MediaTimeout bounds one file send: the local read, CDN upload and
	// submission (default 5m). A FileBox reader that blocks inside Read cannot
	// be interrupted.
	MediaTimeout time.Duration
	// LogoutTimeout bounds one native logout (default 30s).
	LogoutTimeout time.Duration
	// MaxFileBytes bounds outgoing file reads in MessageSendFile (default 100 MiB,
	// capped at 512 MiB).
	MaxFileBytes int
	// VoiceTranscoder optionally converts non-SILK audio files into SILK v3.
	VoiceTranscoder VoiceTranscoder
	// OnQRCode receives the raw QR PNG. The same image is emitted as a scan
	// event with a data URI.
	OnQRCode func(png []byte)
}

type recoverSessionFunc func(context.Context, *client.LoginClient, *credential.Store, *client.AccountState, client.AccountOptions, string, func(credential.RecoveryEvent)) (driver.AccountSession, string, error)

type driverConfig struct {
	login                driver.LoginService
	account              driver.AccountSession
	profile              model.ProfileReader
	runtimeStore         driver.RuntimeStateStore
	recoverSession       recoverSessionFunc
	requireExternalLogin bool
}
