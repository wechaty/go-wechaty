package store

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"testing"
)

func TestStoreContract(t *testing.T) {
	adapters := []struct {
		name string
		new  func(*testing.T) Store
	}{
		{name: "memory", new: func(*testing.T) Store { return NewMemoryStore() }},
		{name: "local", new: func(t *testing.T) Store {
			store, err := NewLocalStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			return store
		}},
	}
	for _, adapter := range adapters {
		t.Run(adapter.name, func(t *testing.T) {
			ctx := context.Background()
			store := adapter.new(t)
			if err := store.Put(ctx, "meta/contacts.json", bytes.NewReader([]byte("hello")), 5); err != nil {
				t.Fatal(err)
			}
			data, err := fs.ReadFile(store, "meta/contacts.json")
			if err != nil || string(data) != "hello" {
				t.Fatalf("read = %q, %v", data, err)
			}
			info, err := store.Stat("meta/contacts.json")
			if err != nil || info.Size() != 5 || info.IsDir() {
				t.Fatalf("stat = %+v, %v", info, err)
			}
			entries, err := store.ReadDir("meta")
			if err != nil || len(entries) != 1 || entries[0].Name() != "contacts.json" {
				t.Fatalf("readdir = %+v, %v", entries, err)
			}
			if err := store.Put(ctx, "meta/contacts.json", bytes.NewReader([]byte("world!")), 6); err != nil {
				t.Fatal(err)
			}
			if data, err := fs.ReadFile(store, "meta/contacts.json"); err != nil || string(data) != "world!" {
				t.Fatalf("overwrite = %q, %v", data, err)
			}
			if err := store.Put(ctx, "meta/contacts.json", bytes.NewReader([]byte("x")), 2); err == nil {
				t.Fatal("size mismatch accepted")
			}
			if _, err := store.Open("../escape"); err == nil {
				t.Fatal("invalid path accepted")
			}
			if err := store.Delete(ctx, "missing"); err != nil {
				t.Fatalf("delete missing = %v", err)
			}
			if err := store.Delete(ctx, "meta/contacts.json"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Open("meta/contacts.json"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("missing open = %v", err)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if err := store.Put(cancelled, "cancelled", bytes.NewReader(nil), 0); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled put = %v", err)
			}
		})
	}
}
