// Package runtimestore persists online puppet runtime state (contacts, rooms,
// room members, announcements, and sync sequences) over any store.Store.
package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"sync"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/driver"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/store"
)

const (
	currentSchemaVersion = 1
	maxRuntimeStateBytes = 32 << 20
)

// Store persists per-account RuntimeState snapshots into an store.Store.
type Store struct {
	mu      sync.Mutex
	backend store.Store
	prefix  string
}

var _ driver.RuntimeStateStore = (*Store)(nil)

// New constructs a RuntimeStateStore backed by backend.
func New(backend store.Store) (*Store, error) {
	if backend == nil {
		return nil, errors.New("runtimestore: nil store backend")
	}
	return &Store{backend: backend, prefix: "runtime"}, nil
}

func (s *Store) keyFor(account string) (string, error) {
	if account == "" {
		return "", errors.New("runtimestore: empty account")
	}
	sum := sha256.Sum256([]byte(account))
	return s.prefix + "/" + hex.EncodeToString(sum[:16]) + ".json", nil
}

// LoadRuntimeState loads the persisted RuntimeState for account, returning
// (nil, nil) when no state has been saved yet.
func (s *Store) LoadRuntimeState(ctx context.Context, account string) (*driver.RuntimeState, error) {
	key, err := s.keyFor(account)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := s.backend.OpenContext(ctx, key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxRuntimeStateBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxRuntimeStateBytes {
		return nil, errors.New("runtimestore: state exceeds size limit")
	}
	var state driver.RuntimeState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	if state.Version != currentSchemaVersion {
		return nil, errors.New("runtimestore: unsupported state schema version")
	}
	if state.Contacts == nil {
		state.Contacts = make(map[string]driver.RuntimeContact)
	}
	if state.Rooms == nil {
		state.Rooms = make(map[string]driver.RuntimeRoom)
	}
	return &state, nil
}

// SaveRuntimeState atomically persists state for account.
func (s *Store) SaveRuntimeState(ctx context.Context, account string, state *driver.RuntimeState) error {
	if state == nil {
		return errors.New("runtimestore: nil state")
	}
	key, err := s.keyFor(account)
	if err != nil {
		return err
	}
	copyState := *state
	copyState.Version = currentSchemaVersion
	raw, err := json.Marshal(&copyState)
	if err != nil {
		return err
	}
	if len(raw) > maxRuntimeStateBytes {
		return errors.New("runtimestore: state exceeds size limit")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backend.Put(ctx, key, bytes.NewReader(raw), int64(len(raw)))
}
