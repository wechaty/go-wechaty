// Package store defines the backend-neutral Store interface together with
// in-memory and private local-filesystem implementations.
package store

import (
	"context"
	"io"
	"io/fs"
)

// Store is the single backend-neutral storage contract used by imports and
// snapshots.
//
// Reads use fs.FS. Writes are whole-object Put operations so that local and
// object-storage adapters share the same semantics: after Put returns, the
// object is fully visible. Implementations must reject invalid fs paths, map
// missing objects to fs.ErrNotExist, and treat Delete of a missing object as a
// successful no-op.
type Store interface {
	fs.FS
	fs.StatFS
	fs.ReadDirFS

	OpenContext(ctx context.Context, name string) (fs.File, error)
	Put(ctx context.Context, name string, reader io.Reader, size int64) error
	Delete(ctx context.Context, name string) error
}
