package client

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// SyncCursorStore persists one opaque NewSync cursor per account.
type SyncCursorStore interface {
	Load(ctx context.Context, account string) ([]byte, error)
	Save(ctx context.Context, account string, cursor []byte) error
}

// ErrSyncStore reports unusable persisted sync state. It never includes cursor
// bytes.
var ErrSyncStore = errors.New("invalid sync cursor store")

// FileSyncStore encrypts one cursor per account under a caller-supplied 32-byte
// key. Files are 0600 in a 0700 directory. The caller owns the store and should
// call Close to zero the key.
type FileSyncStore struct {
	mu     sync.Mutex
	dir    string
	key    [32]byte
	closed bool
}

const maxCursorFileBytes = 128 << 10

// NewFileSyncStore creates or opens a private cursor directory.
func NewFileSyncStore(dir string, key []byte) (*FileSyncStore, error) {
	if len(key) != 32 || dir == "" {
		return nil, ErrSyncStore
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, ErrSyncStore
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrSyncStore
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, ErrSyncStore
	}
	store := &FileSyncStore{dir: dir}
	copy(store.key[:], key)
	return store, nil
}

// Close zeroes the store key.
func (s *FileSyncStore) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.key {
		s.key[i] = 0
	}
	s.closed = true
	return nil
}

// Load returns the persisted cursor, or nil when none exists.
func (s *FileSyncStore) Load(ctx context.Context, account string) ([]byte, error) {
	if s == nil {
		return nil, ErrSyncStore
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if account == "" {
		return nil, ErrSyncStore
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrSyncStore
	}
	path := s.path(account)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxCursorFileBytes {
		return nil, ErrSyncStore
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > maxCursorFileBytes || len(raw) < 4+12+16 {
		return nil, ErrSyncStore
	}
	if !bytes.Equal(raw[:4], []byte("WXC1")) {
		return nil, ErrSyncStore
	}
	nonce := raw[4:16]
	ciphertext := raw[16:]
	gcm, err := s.gcm()
	if err != nil {
		return nil, ErrSyncStore
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, cursorAAD(account))
	if err != nil || len(plain) > 65536 {
		return nil, ErrSyncStore
	}
	return append([]byte(nil), plain...), nil
}

// Save atomically writes an encrypted cursor.
func (s *FileSyncStore) Save(ctx context.Context, account string, cursor []byte) error {
	if s == nil {
		return ErrSyncStore
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if account == "" || len(cursor) > 65536 {
		return ErrSyncStore
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrSyncStore
	}
	gcm, err := s.gcm()
	if err != nil {
		return ErrSyncStore
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return ErrSyncStore
	}
	sealed := gcm.Seal(nil, nonce, cursor, cursorAAD(account))
	raw := make([]byte, 0, 4+len(nonce)+len(sealed))
	raw = append(raw, []byte("WXC1")...)
	raw = append(raw, nonce...)
	raw = append(raw, sealed...)
	tmp, err := os.CreateTemp(s.dir, ".cursor-*")
	if err != nil {
		return ErrSyncStore
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return ErrSyncStore
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return ErrSyncStore
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return ErrSyncStore
	}
	if err := tmp.Close(); err != nil {
		return ErrSyncStore
	}
	if err := os.Rename(tmpName, s.path(account)); err != nil {
		return ErrSyncStore
	}
	ok = true
	return nil
}

func (s *FileSyncStore) gcm() (cipher.AEAD, error) {
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s *FileSyncStore) path(account string) string {
	sum := sha256.Sum256([]byte(account))
	return filepath.Join(s.dir, "sync-cursor-"+hex.EncodeToString(sum[:16])+".bin")
}

func cursorAAD(account string) []byte {
	return []byte("wechaty-puppet-linux-sync-cursor:" + account)
}

// LoadSyncCursor reads the persisted cursor for this account, if configured.
func (c *AccountClient) LoadSyncCursor(ctx context.Context) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store == nil {
		return nil, nil
	}
	if c.state.OwnUsername == "" {
		return nil, ErrInvalidQuery
	}
	cursor, err := c.store.Load(ctx, c.state.OwnUsername)
	if err != nil {
		return nil, err
	}
	if len(cursor) > 65536 {
		return nil, ErrSyncStore
	}
	return cursor, nil
}

// SaveSyncCursor commits the cursor after the caller handled its commands. The
// caller must call this only after processing the batch; this gives at-least-once
// delivery when a process stops between handling and commit.
func (c *AccountClient) SaveSyncCursor(ctx context.Context, cursor []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store == nil {
		return nil
	}
	if c.state.OwnUsername == "" || len(cursor) > 65536 {
		return ErrSyncStore
	}
	return c.store.Save(ctx, c.state.OwnUsername, cursor)
}
