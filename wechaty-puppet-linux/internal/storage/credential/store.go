// Package credentialstore implements AES-256-GCM authenticated persistence for
// native WeChat AccountState credentials, supporting both owner-only local
// directories and pluggable store.Store / KeyProvider backends.
package credential

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/client"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/store"
)

const (
	ticketVersion      = 1
	ticketMagic        = "WXT1"
	KeyBytes           = 32
	maxTicketFileBytes = 16 << 20
	ticketAAD          = "wechaty-puppet-linux-login-ticket:v1"
	storeBlobKey       = "credentials/ticket.bin"
)

// KeyProvider supplies a 32-byte AES-256 key used to authenticate and encrypt
// persisted AccountState credentials and sync cursors. Callers deploying to
// servers can inject a KMS, Vault, or environment-backed provider.
type KeyProvider interface {
	Key() ([]byte, error)
}

// KeyProviderFunc adapts a plain function into a KeyProvider.
type KeyProviderFunc func() ([]byte, error)

// Key implements KeyProvider.
func (f KeyProviderFunc) Key() ([]byte, error) { return f() }

// StaticKeyProvider returns a copy of a fixed 32-byte key.
func StaticKeyProvider(key []byte) (KeyProvider, error) {
	if len(key) != KeyBytes {
		return nil, errors.New("credentialstore: key must be 32 bytes")
	}
	copied := append([]byte(nil), key...)
	return KeyProviderFunc(func() ([]byte, error) {
		return append([]byte(nil), copied...), nil
	}), nil
}

// Store encrypts and persists client.AccountState records using AES-256-GCM.
type Store struct {
	mu     sync.Mutex
	dir    string
	kv     store.Store
	key    [KeyBytes]byte
	closed bool
}

type ticketPayload struct {
	Version int                  `json:"version"`
	State   *client.AccountState `json:"state"`
}

// Open opens a private (0700) directory-backed credential store. If keyProvider
// is nil, an owner-only (0600) 32-byte key file is loaded or created at
// <dir>/ticket.key.
func Open(dir string, keyProvider KeyProvider) (*Store, error) {
	if dir == "" {
		return nil, errors.New("credentialstore: empty directory")
	}
	if err := EnsurePrivateDir(dir); err != nil {
		return nil, err
	}
	var key [KeyBytes]byte
	if keyProvider == nil {
		var err error
		key, err = loadOrCreateKeyFile(filepath.Join(dir, "ticket.key"))
		if err != nil {
			return nil, err
		}
	} else {
		raw, err := keyProvider.Key()
		if err != nil {
			return nil, err
		}
		defer zeroBytes(raw)
		if len(raw) != KeyBytes {
			return nil, errors.New("credentialstore: key provider did not return 32 bytes")
		}
		copy(key[:], raw)
	}
	return &Store{dir: dir, key: key}, nil
}

// OpenStore opens a credential store backed by any store.Store (for
// example in-memory or cloud object storage) with a required KeyProvider.
func OpenStore(kv store.Store, keyProvider KeyProvider) (*Store, error) {
	if kv == nil {
		return nil, errors.New("credentialstore: nil store")
	}
	if keyProvider == nil {
		return nil, errors.New("credentialstore: key provider is required for custom store")
	}
	raw, err := keyProvider.Key()
	if err != nil {
		return nil, err
	}
	defer zeroBytes(raw)
	if len(raw) != KeyBytes {
		return nil, errors.New("credentialstore: key provider did not return 32 bytes")
	}
	var key [KeyBytes]byte
	copy(key[:], raw)
	return &Store{kv: kv, key: key}, nil
}

// Key returns a copy of the 32-byte encryption key (e.g. for client.NewFileSyncStore).
// Callers must zero the returned slice after use.
func (s *Store) Key() []byte {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	out := make([]byte, KeyBytes)
	copy(out, s.key[:])
	return out
}

// Close zeroes the in-memory encryption key and rejects subsequent operations.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	zeroBytes(s.key[:])
	s.closed = true
	return nil
}

// Load decrypts and validates the persisted AccountState. Returns (nil, nil)
// when no credential has been saved yet.
func (s *Store) Load(ctx context.Context) (*client.AccountState, error) {
	if s == nil {
		return nil, errors.New("credentialstore: store is not initialized")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("credentialstore: store is closed")
	}
	raw, found, err := s.readRawLocked(ctx)
	if err != nil || !found {
		return nil, err
	}
	return s.openLocked(raw)
}

// Save validates, encrypts, and atomically writes the AccountState.
func (s *Store) Save(ctx context.Context, state *client.AccountState) error {
	if s == nil {
		return errors.New("credentialstore: store is not initialized")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if state == nil {
		return errors.New("credentialstore: nil account state")
	}
	if err := state.Validate(); err != nil {
		return fmt.Errorf("credentialstore: invalid account state: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("credentialstore: store is closed")
	}
	raw, err := s.sealLocked(state)
	if err != nil {
		return err
	}
	return s.writeRawLocked(ctx, raw)
}

// Clear removes any persisted credential blob.
func (s *Store) Clear(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("credentialstore: store is closed")
	}
	if s.kv != nil {
		err := s.kv.Delete(ctx, storeBlobKey)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	err := os.Remove(filepath.Join(s.dir, "ticket.bin"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Store) readRawLocked(ctx context.Context) ([]byte, bool, error) {
	if s.kv != nil {
		rc, err := s.kv.OpenContext(ctx, storeBlobKey)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		defer func() { _ = rc.Close() }()
		raw, err := io.ReadAll(io.LimitReader(rc, maxTicketFileBytes+1))
		if err != nil {
			return nil, false, err
		}
		if len(raw) > maxTicketFileBytes {
			return nil, false, errors.New("credentialstore: encrypted ticket too large")
		}
		return raw, true, nil
	}
	path := filepath.Join(s.dir, "ticket.bin")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("credentialstore: stat: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxTicketFileBytes {
		return nil, false, errors.New("credentialstore: unsafe ticket file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, false, errors.New("credentialstore: ticket file is not owner-only")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("credentialstore: read: %w", err)
	}
	return raw, true, nil
}

func (s *Store) writeRawLocked(ctx context.Context, raw []byte) error {
	if s.kv != nil {
		return s.kv.Put(ctx, storeBlobKey, bytes.NewReader(raw), int64(len(raw)))
	}
	return WritePrivateFile(s.dir, "ticket.bin", raw)
}

func (s *Store) sealLocked(state *client.AccountState) ([]byte, error) {
	plain, err := json.Marshal(ticketPayload{Version: ticketVersion, State: state})
	if err != nil {
		return nil, errors.New("credentialstore: marshal failed")
	}
	defer zeroBytes(plain)
	if len(plain) > maxTicketFileBytes {
		return nil, errors.New("credentialstore: account state too large")
	}
	gcm, err := s.gcmLocked()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nil, nonce, plain, []byte(ticketAAD))
	raw := make([]byte, 0, len(ticketMagic)+len(nonce)+len(sealed))
	raw = append(raw, []byte(ticketMagic)...)
	raw = append(raw, nonce...)
	raw = append(raw, sealed...)
	if len(raw) > maxTicketFileBytes {
		return nil, errors.New("credentialstore: encrypted ticket too large")
	}
	return raw, nil
}

func (s *Store) openLocked(raw []byte) (*client.AccountState, error) {
	if len(raw) < len(ticketMagic)+12+16 || !bytes.Equal(raw[:len(ticketMagic)], []byte(ticketMagic)) {
		return nil, errors.New("credentialstore: invalid header")
	}
	gcm, err := s.gcmLocked()
	if err != nil {
		return nil, err
	}
	nonce := raw[len(ticketMagic) : len(ticketMagic)+12]
	plain, err := gcm.Open(nil, nonce, raw[len(ticketMagic)+12:], []byte(ticketAAD))
	if err != nil {
		return nil, errors.New("credentialstore: authentication failed")
	}
	defer zeroBytes(plain)
	var payload ticketPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return nil, errors.New("credentialstore: invalid payload")
	}
	if payload.Version != ticketVersion || payload.State == nil {
		return nil, errors.New("credentialstore: unsupported version")
	}
	if err := payload.State.Validate(); err != nil {
		payload.State.Zero()
		return nil, fmt.Errorf("credentialstore: invalid account state: %w", err)
	}
	return payload.State, nil
}

func (s *Store) gcmLocked() (cipher.AEAD, error) {
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func loadOrCreateKeyFile(path string) ([KeyBytes]byte, error) {
	var zero [KeyBytes]byte
	key, err := readKeyFile(path)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return zero, err
	}
	raw := make([]byte, KeyBytes)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return zero, err
	}
	defer zeroBytes(raw)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return readKeyFile(path)
	}
	if err != nil {
		return zero, fmt.Errorf("credentialstore: create key: %w", err)
	}
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		return zero, fmt.Errorf("credentialstore: write key: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return zero, fmt.Errorf("credentialstore: sync key: %w", err)
	}
	if err := file.Close(); err != nil {
		return zero, fmt.Errorf("credentialstore: close key: %w", err)
	}
	var out [KeyBytes]byte
	copy(out[:], raw)
	return out, nil
}

func readKeyFile(path string) ([KeyBytes]byte, error) {
	var key [KeyBytes]byte
	info, err := os.Lstat(path)
	if err != nil {
		return key, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() != KeyBytes {
		return key, errors.New("credentialstore: unsafe key file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return key, errors.New("credentialstore: key file is not owner-only")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return key, fmt.Errorf("credentialstore: read key: %w", err)
	}
	defer zeroBytes(raw)
	if len(raw) != KeyBytes {
		return key, errors.New("credentialstore: invalid key length")
	}
	copy(key[:], raw)
	return key, nil
}

// EnsurePrivateDir ensures dir exists, is not a symlink, and is owner-only (0700).
func EnsurePrivateDir(dir string) error {
	if err := EnsureDirectory(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return errors.New("credentialstore: private directory is not owner-only")
	}
	return nil
}

// EnsureDirectory creates dir with 0700 permissions and rejects symlinks.
func EnsureDirectory(dir string) error {
	if dir == "" {
		return errors.New("credentialstore: empty directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("credentialstore: create directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("credentialstore: path is not a directory")
	}
	return nil
}

// WritePrivateFile atomically writes a 0600 regular file inside dir.
func WritePrivateFile(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".cred-*")
	if err != nil {
		return fmt.Errorf("credentialstore: create temp: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("credentialstore: chmod temp: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("credentialstore: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("credentialstore: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("credentialstore: close temp: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("credentialstore: commit: %w", err)
	}
	committed = true
	return nil
}

func zeroBytes(data []byte) {
	for i := range data {
		data[i] = 0
	}
}
