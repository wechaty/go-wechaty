// Package store provides Store adapters.
package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryStore is an in-memory Store for tests and embedded use.
type MemoryStore struct {
	mu    sync.RWMutex
	files map[string]memoryObject
}

type memoryObject struct {
	data    []byte
	modTime time.Time
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{files: make(map[string]memoryObject)}
}

// Open implements fs.FS.
func (s *MemoryStore) Open(name string) (fs.File, error) {
	return s.open(context.Background(), name)
}

// OpenContext opens a file and checks the context before reading the store.
func (s *MemoryStore) OpenContext(ctx context.Context, name string) (fs.File, error) {
	return s.open(ctx, name)
}

func (s *MemoryStore) open(ctx context.Context, name string) (fs.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if object, ok := s.files[name]; ok {
		return &memoryFile{
			Reader: bytes.NewReader(object.data),
			info: memoryInfo{
				name:    name,
				size:    int64(len(object.data)),
				mode:    0o600,
				modTime: object.modTime,
			},
		}, nil
	}
	if name == "." || s.isDirLocked(name) {
		return &memoryDirFile{store: s, name: name}, nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// Stat implements fs.StatFS.
func (s *MemoryStore) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if object, ok := s.files[name]; ok {
		return memoryInfo{name: name, size: int64(len(object.data)), mode: 0o600, modTime: object.modTime}, nil
	}
	if name == "." || s.isDirLocked(name) {
		return memoryInfo{name: name, mode: fs.ModeDir | 0o700}, nil
	}
	return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
}

// ReadDir implements fs.ReadDirFS.
func (s *MemoryStore) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if name != "." {
		if _, ok := s.files[name]; ok {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
		}
		if !s.isDirLocked(name) {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
		}
	}
	prefix := ""
	if name != "." {
		prefix = name + "/"
	}
	type child struct {
		name  string
		dir   bool
		size  int64
		mtime time.Time
	}
	children := make(map[string]child)
	for file, object := range s.files {
		if !strings.HasPrefix(file, prefix) {
			continue
		}
		rest := strings.TrimPrefix(file, prefix)
		if rest == "" {
			continue
		}
		if index := strings.IndexByte(rest, '/'); index >= 0 {
			childName := rest[:index]
			children[childName] = child{name: childName, dir: true}
			continue
		}
		children[rest] = child{name: rest, size: int64(len(object.data)), mtime: object.modTime}
	}
	names := make([]string, 0, len(children))
	for childName := range children {
		names = append(names, childName)
	}
	sort.Strings(names)
	entries := make([]fs.DirEntry, 0, len(names))
	for _, childName := range names {
		entry := children[childName]
		mode := fs.FileMode(0o600)
		if entry.dir {
			mode = fs.ModeDir | 0o700
		}
		entries = append(entries, fs.FileInfoToDirEntry(memoryInfo{
			name:    prefix + childName,
			size:    entry.size,
			mode:    mode,
			modTime: entry.mtime,
		}))
	}
	return entries, nil
}

// Put writes a complete object; it is not visible until the call returns.
func (s *MemoryStore) Put(ctx context.Context, name string, reader io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !fs.ValidPath(name) || name == "." {
		return &fs.PathError{Op: "put", Path: name, Err: fs.ErrInvalid}
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	if size >= 0 && int64(len(data)) != size {
		return fmt.Errorf("store: size mismatch for %s: got %d, want %d", name, len(data), size)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for ancestor := path.Dir(name); ancestor != "."; ancestor = path.Dir(ancestor) {
		if _, exists := s.files[ancestor]; exists {
			return &fs.PathError{Op: "put", Path: name, Err: errors.New("parent is a file")}
		}
	}
	for existing := range s.files {
		if strings.HasPrefix(existing, name+"/") {
			return &fs.PathError{Op: "put", Path: name, Err: errors.New("path is a directory")}
		}
	}
	s.files[name] = memoryObject{data: append([]byte(nil), data...), modTime: time.Now().UTC()}
	return nil
}

// Delete removes an object. A missing object is a successful no-op.
func (s *MemoryStore) Delete(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !fs.ValidPath(name) || name == "." {
		return &fs.PathError{Op: "delete", Path: name, Err: fs.ErrInvalid}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.files[name]; ok {
		delete(s.files, name)
		return nil
	}
	if s.isDirLocked(name) {
		return &fs.PathError{Op: "delete", Path: name, Err: errors.New("path is a directory")}
	}
	return nil
}

func (s *MemoryStore) isDirLocked(name string) bool {
	prefix := name
	if name != "." {
		prefix += "/"
	}
	for file := range s.files {
		if strings.HasPrefix(file, prefix) {
			return true
		}
	}
	return false
}

type memoryFile struct {
	*bytes.Reader
	info memoryInfo
}

func (f *memoryFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *memoryFile) Close() error               { return nil }

type memoryDirFile struct {
	store     *MemoryStore
	name      string
	remaining []fs.DirEntry
}

func (f *memoryDirFile) Stat() (fs.FileInfo, error) {
	return memoryInfo{name: f.name, mode: fs.ModeDir | 0o700}, nil
}
func (f *memoryDirFile) Close() error { return nil }
func (f *memoryDirFile) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: f.name, Err: errors.New("is a directory")}
}
func (f *memoryDirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if f.remaining == nil {
		entries, err := f.store.ReadDir(f.name)
		if err != nil {
			return nil, err
		}
		f.remaining = entries
	}
	if len(f.remaining) == 0 {
		return nil, io.EOF
	}
	if n <= 0 || n >= len(f.remaining) {
		out := f.remaining
		f.remaining = nil
		return out, nil
	}
	out := f.remaining[:n]
	f.remaining = f.remaining[n:]
	return out, nil
}

type memoryInfo struct {
	name    string
	size    int64
	mode    fs.FileMode
	modTime time.Time
}

func (i memoryInfo) Name() string       { return path.Base(i.name) }
func (i memoryInfo) Size() int64        { return i.size }
func (i memoryInfo) Mode() fs.FileMode  { return i.mode }
func (i memoryInfo) ModTime() time.Time { return i.modTime }
func (i memoryInfo) IsDir() bool        { return i.mode.IsDir() }
func (i memoryInfo) Sys() any           { return nil }
