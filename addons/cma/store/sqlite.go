package store

import (
	"context"
	"fmt"

	_ "modernc.org/sqlite" // registers the "sqlite" driver the kit opens: pure Go, so the adapter stays CGO-free

	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
)

// noun is what the kit's messages call the adapter's process.
const noun = "adapter"

// OpenSQLite opens (creating if needed) the SQLite store at path and applies the pending migrations, the kit's and the
// store's. A second adapter on the same file fails with kitstore.ErrInUse instead of sharing it (kitstore.OpenSQLite).
// A file an earlier build of the adapter wrote fails with ErrEarlierLayout, unchanged.
func OpenSQLite(ctx context.Context, path string, opts Options) (*Store, error) {
	db, err := kitstore.OpenSQLite(ctx, path, kitstore.Options{Noun: noun, Log: opts.Log, OnDeposed: opts.OnDeposed,
		AddonVersionTable: versionTable, Prepare: refuseEarlierLayout(sqliteEarlierLayout)})
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, db, "migrations/sqlite"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open sqlite store %q: %w", path, err)
	}
	return newStore(db, opts), nil
}
