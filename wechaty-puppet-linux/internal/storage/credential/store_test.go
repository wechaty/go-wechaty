package credential

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/client"
	"github.com/wechaty/go-wechaty/wechaty-puppet-linux/internal/store"
)

func testState(t *testing.T) *client.AccountState {
	t.Helper()
	device, err := client.NewDeviceProfile("UnifiedPCLinux x86_64")
	if err != nil {
		t.Fatal(err)
	}
	state := &client.AccountState{
		Schema:      1,
		Device:      *device,
		UIN:         12345,
		OwnUsername: "wxid_test",
		Cookie:      []byte{1, 2, 3},
		SessionKey:  bytes.Repeat([]byte{4}, 16),
		RequestKey:  bytes.Repeat([]byte{5}, 24),
		ResponseKey: bytes.Repeat([]byte{6}, 24),
		AutoAuthKey: []byte("auto"),
		KeyInfo:     []byte("info"),
		AuthSnapshot: client.AuthSnapshot{
			Response: []byte("r"),
			Auth:     []byte("a"),
			Account:  []byte("ac"),
			Network:  []byte("n"),
			AXAuth:   []byte("ax"),
		},
		LongHost:  "long.weixin.qq.com",
		ShortHost: "short.weixin.qq.com",
	}
	if err := state.Validate(); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestStoreDirAndCustomStoreRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cred")
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	if loaded, err := s.Load(context.Background()); err != nil || loaded != nil {
		t.Fatalf("empty load = %v, %v", loaded, err)
	}
	st := testState(t)
	defer st.Zero()
	if err := s.Save(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.Load(context.Background())
	if err != nil || loaded == nil || loaded.OwnUsername != st.OwnUsername {
		t.Fatalf("loaded = %v, %v", loaded, err)
	}
	loaded.Zero()

	// Tamper detection
	raw, _ := os.ReadFile(filepath.Join(dir, "ticket.bin"))
	raw[len(raw)-1] ^= 0xff
	_ = os.WriteFile(filepath.Join(dir, "ticket.bin"), raw, 0o600)
	if _, err := s.Load(context.Background()); err == nil {
		t.Fatal("expected tamper error")
	}
	if err := s.Clear(context.Background()); err != nil {
		t.Fatal(err)
	}
	if loaded, err := s.Load(context.Background()); err != nil || loaded != nil {
		t.Fatalf("after clear = %v, %v", loaded, err)
	}

	// Pluggable store.Store + StaticKeyProvider
	kp, err := StaticKeyProvider(bytes.Repeat([]byte{0x99}, KeyBytes))
	if err != nil {
		t.Fatal(err)
	}
	kv := store.NewMemoryStore()
	memCred, err := OpenStore(kv, kp)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = memCred.Close() }()
	if err := memCred.Save(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	got, err := memCred.Load(context.Background())
	if err != nil || got == nil || got.UIN != st.UIN {
		t.Fatalf("memCred load = %v, %v", got, err)
	}
	got.Zero()
}
