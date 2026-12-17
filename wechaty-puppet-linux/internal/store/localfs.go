package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// LocalStore is a directory-backed Store. Paths are relative to
// Root and use fs.ValidPath semantics.
type LocalStore struct {
	root string
}

var _ Store = (*LocalStore)(nil)

// NewLocalStore creates or opens a private root directory.
func NewLocalStore(root string) (*LocalStore, error) {
	if root == "" {
		return nil, errors.New("store: empty local root")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("store: resolve root: %w", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("store: create root: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("store: resolve root links: %w", err)
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.IsDir() {
		return nil, errors.New("store: local root is not a directory")
	}
	return &LocalStore{root: resolved}, nil
}

// Open implements fs.FS.
func (s *LocalStore) Open(name string) (fs.File, error) {
	return s.open(context.Background(), name)
}

// OpenContext checks the context before opening the file.
func (s *LocalStore) OpenContext(ctx context.Context, name string) (fs.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.open(ctx, name)
}

func (s *LocalStore) open(ctx context.Context, name string) (fs.File, error) {
	path, err := s.objectPath(name, true)
	if err != nil {
		return nil, err
	}
	if err := checkParents(s.root, path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, &fs.PathError{Op: "open", Path: name, Err: errors.New("symlink rejected")}
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, &fs.PathError{Op: "open", Path: name, Err: errors.New("source changed")}
	}
	if err := ctx.Err(); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// Stat implements fs.StatFS.
func (s *LocalStore) Stat(name string) (fs.FileInfo, error) {
	path, err := s.objectPath(name, true)
	if err != nil {
		return nil, err
	}
	if err := checkParents(s.root, path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	if err != nil {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: err}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: errors.New("symlink rejected")}
	}
	return info, nil
}

// ReadDir implements fs.ReadDirFS.
func (s *LocalStore) ReadDir(name string) ([]fs.DirEntry, error) {
	path, err := s.objectPath(name, true)
	if err != nil {
		return nil, err
	}
	if err := checkParents(s.root, path); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: err}
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: err}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("symlink rejected")}
		}
	}
	return entries, nil
}

// Put writes a complete object and atomically publishes it under name.
func (s *LocalStore) Put(ctx context.Context, name string, reader io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := s.objectPath(name, false)
	if err != nil {
		return err
	}
	if err := ensureParent(s.root, path); err != nil {
		return &fs.PathError{Op: "put", Path: name, Err: err}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return &fs.PathError{Op: "put", Path: name, Err: err}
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
		return &fs.PathError{Op: "put", Path: name, Err: err}
	}
	written, err := io.Copy(tmp, reader)
	if err != nil {
		return &fs.PathError{Op: "put", Path: name, Err: err}
	}
	if size >= 0 && written != size {
		return &fs.PathError{Op: "put", Path: name, Err: fmt.Errorf("size mismatch: got %d, want %d", written, size)}
	}
	if err := tmp.Sync(); err != nil {
		return &fs.PathError{Op: "put", Path: name, Err: err}
	}
	if err := tmp.Close(); err != nil {
		return &fs.PathError{Op: "put", Path: name, Err: err}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return &fs.PathError{Op: "put", Path: name, Err: err}
	}
	committed = true
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// Delete removes a file. A missing object is a successful no-op.
func (s *LocalStore) Delete(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := s.objectPath(name, false)
	if err != nil {
		return err
	}
	if err := checkParents(s.root, path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return &fs.PathError{Op: "delete", Path: name, Err: err}
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &fs.PathError{Op: "delete", Path: name, Err: err}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return &fs.PathError{Op: "delete", Path: name, Err: errors.New("symlink rejected")}
	}
	if info.IsDir() {
		return &fs.PathError{Op: "delete", Path: name, Err: errors.New("path is a directory")}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return &fs.PathError{Op: "delete", Path: name, Err: err}
	}
	return nil
}

func (s *LocalStore) objectPath(name string, allowRoot bool) (string, error) {
	if !fs.ValidPath(name) || (!allowRoot && name == ".") {
		return "", &fs.PathError{Op: "store", Path: name, Err: fs.ErrInvalid}
	}
	path := filepath.Join(s.root, filepath.FromSlash(name))
	if path != s.root && !strings.HasPrefix(path, s.root+string(filepath.Separator)) {
		return "", &fs.PathError{Op: "store", Path: name, Err: fs.ErrInvalid}
	}
	return path, nil
}

func checkParents(root, path string) error {
	parent := filepath.Dir(path)
	for parent != root {
		next := filepath.Dir(parent)
		if next == parent || len(parent) < len(root) {
			break
		}
		info, err := os.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("unsafe parent path")
		}
		parent = next
	}
	return nil
}

func ensureParent(root, path string) error {
	parent := filepath.Dir(path)
	var missing []string
	for current := parent; ; current = filepath.Dir(current) {
		if len(current) < len(root) {
			break
		}
		info, err := os.Lstat(current)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return errors.New("unsafe parent path")
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, current)
		next := filepath.Dir(current)
		if next == current {
			break
		}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(missing[i])
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe parent path")
		}
	}
	return nil
}
