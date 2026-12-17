package client

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func testStoreKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func TestFileSyncStoreRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := NewFileSyncStore(dir, testStoreKey(1))
	if err != nil {
		t.Fatal(err)
	}
	cursor := []byte("opaque-sync-cursor")
	if got, err := store.Load(context.Background(), "wxid_synthetic"); err != nil || got != nil {
		t.Fatalf("missing load = %x, %v", got, err)
	}
	if err := store.Save(context.Background(), "wxid_synthetic", cursor); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(context.Background(), "wxid_synthetic")
	if err != nil || !bytes.Equal(got, cursor) {
		t.Fatalf("load = %x, %v", got, err)
	}
	if _, err := store.Load(context.Background(), "other-account"); err != nil {
		t.Fatalf("missing other account = %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, %v", entries, err)
	}
	sourcePath := filepath.Join(dir, entries[0].Name())
	info, err := os.Stat(sourcePath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
	if err := os.Rename(sourcePath, store.path("other-account")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(context.Background(), "other-account"); !errors.Is(err, ErrSyncStore) {
		t.Fatalf("different account AAD error = %v", err)
	}
}

func TestFileSyncStoreWrongKeyAndTamper(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := NewFileSyncStore(dir, testStoreKey(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), "wxid_synthetic", []byte("cursor")); err != nil {
		t.Fatal(err)
	}
	wrong, err := NewFileSyncStore(dir, testStoreKey(2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrong.Load(context.Background(), "wxid_synthetic"); !errors.Is(err, ErrSyncStore) {
		t.Fatalf("wrong key error = %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal(err)
	}
	path := filepath.Join(dir, entries[0].Name())
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(context.Background(), "wxid_synthetic"); !errors.Is(err, ErrSyncStore) {
		t.Fatalf("tamper error = %v", err)
	}
}

func TestFileSyncStoreBoundsAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileSyncStore(dir, testStoreKey(1)); err == nil {
		t.Fatal("public directory accepted")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := NewFileSyncStore(dir, testStoreKey(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), "wxid_synthetic", make([]byte, 65537)); !errors.Is(err, ErrSyncStore) {
		t.Fatalf("oversized cursor error = %v", err)
	}
	if _, err := NewFileSyncStore(dir, []byte{1}); err == nil {
		t.Fatal("short key accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Load(ctx, "wxid_synthetic"); err == nil {
		t.Fatal("canceled load accepted")
	}
	if err := store.Save(ctx, "wxid_synthetic", []byte("x")); err == nil {
		t.Fatal("canceled save accepted")
	}
}

func TestAccountClientCursorStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := NewFileSyncStore(dir, testStoreKey(3))
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewAccountClient(testAccountState(t), AccountOptions{SyncStore: store})
	if err != nil {
		t.Fatal(err)
	}
	if cursor, err := client.LoadSyncCursor(context.Background()); err != nil || cursor != nil {
		t.Fatalf("initial cursor = %x, %v", cursor, err)
	}
	cursor := []byte("persisted-cursor")
	if err := client.SaveSyncCursor(context.Background(), cursor); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewAccountClient(testAccountState(t), AccountOptions{SyncStore: store})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.LoadSyncCursor(context.Background())
	if err != nil || !bytes.Equal(got, cursor) {
		t.Fatalf("reopened cursor = %x, %v", got, err)
	}
}
