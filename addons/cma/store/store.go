// Package store keeps the adapter's state where a restart finds it: the kit's task state (the A2A tasks, the message
// IDs that started or joined them) and each A2A context's CMA session, which the kit keeps as the context's ref. It
// runs on SQLite (one file, one adapter) or Postgres (shared by replicas).
//
// Each agent the adapter serves is a store owner, the caller the check runs its calls as: auth.Caller for the legacy
// agent, as in every earlier release, and its own owner for each ClaudeManagedAgent. Tasks and message IDs belong to
// the owner that created them, as the kit keeps them, and a call without an authenticated caller is refused; each
// session is its owner's context's ref.
//
// Beside the kit's tables, the store keeps one of its own, the claims of Claude Managed Agents IDs (Claim): each ID is
// held by the one namespace that claimed it first. Its migrations run after the kit's and are recorded in a version
// table of the store's own (cma_schema_migrations).
//
// A database the adapter's builds before the kit wrote, which kept the sessions in a table of the adapter's
// (context_sessions) and its migrations in a version table (schema_migrations) this build never makes, is refused at
// the open, by either table, before anything is written (ErrEarlierLayout). Builds since the kit that keep no table of
// their own refuse the same two tables and ignore the rest, so they still open a database this build migrated.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"

	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
)

// ErrEarlierLayout is the open's refusal of a database an earlier build of the adapter wrote: this build cannot read
// its layout, and changes nothing in it. Its text leads with the reason, which a log line's cut of a long error
// (telemetry.MaxLogErrorBytes) keeps.
var ErrEarlierLayout = errors.New("the store holds an earlier adapter's layout, which this version does not read: " +
	"start it on a new store (a new SQLite file, or an empty Postgres database or schema)")

// Session is an A2A context's CMA session.
type Session struct {
	// Owner is the caller whose context it is.
	Owner     string
	ContextID string
	SessionID string
	// LastActive is when the context was last active: a message for it arrived, or a turn of it started or ended.
	LastActive time.Time
}

// Options configures a store.
type Options struct {
	// Now stamps each task's update time. Nil is time.Now.
	Now func() time.Time
	// Log receives what the store finds worth a warning. Nil is slog.Default().
	Log *slog.Logger
	// OnDeposed, on Postgres, runs when a write finds that another replica has taken the lease since this store took
	// it, before the write fails with kitstore.ErrDeposed. It runs in the writer's goroutine and must not call the
	// store. The adapter ends its process in it: the error alone would reach whichever caller the write was made for.
	// It does not run for a store that holds no epoch (a standby's, or one that released its lease).
	OnDeposed func()
}

// Store is the adapter's state on SQLite or Postgres: the kit's task state, whose database's lease (TryLead, Renew,
// Release, CurrentLeader) fences every write. It implements taskstore.Store. A task's create or update leaves its
// context's activity alone: a context's activity is a message's arrival (TouchContext) and its session's turns
// (PutSession, TouchSession).
type Store struct {
	*kitstore.Store
}

var _ taskstore.Store = (*Store)(nil)

func newStore(db *kitstore.DB, opts Options) *Store {
	return &Store{Store: kitstore.NewStore(db, kitstore.TaskOptions{Now: opts.Now})}
}

// migrationFiles are the store's migrations, one directory per backend, which run after the kit's.
//
//go:embed migrations/sqlite/*.sql migrations/postgres/*.sql
var migrationFiles embed.FS

// versionTable records the store's migrations. It is not the kit's default, schema_migrations: the open of this build
// and of every earlier one refuses a database that has that table, as an earlier layout's (refuseEarlierLayout).
const versionTable = "cma_schema_migrations"

// migrate applies the store's pending migrations of the backend whose files are in dir to db, which the kit opened.
func migrate(ctx context.Context, db *kitstore.DB, dir string) error {
	sub, err := fs.Sub(migrationFiles, dir)
	if err != nil {
		return err
	}
	return db.Migrate(ctx, sub)
}

// The queries refuseEarlierLayout runs on each backend: whether the database has a table of the earlier layout's.
const (
	sqliteEarlierLayout   = `SELECT COUNT(*) > 0 FROM sqlite_master WHERE type = 'table' AND name IN ('context_sessions', 'schema_migrations')`
	postgresEarlierLayout = `SELECT to_regclass('context_sessions') IS NOT NULL OR to_regclass('schema_migrations') IS NOT NULL`
)

// refuseEarlierLayout is the open's kitstore.Options Prepare: it refuses a database that has a table of the earlier
// layout's (its sessions table, or its version table), found by exists, before the kit's migrations write anything.
func refuseEarlierLayout(exists string) func(ctx context.Context, q kitstore.Querier) error {
	return func(ctx context.Context, q kitstore.Querier) error {
		var earlier bool
		if err := q.QueryRow(ctx, exists).Scan(&earlier); err != nil {
			return err
		}
		if earlier {
			return ErrEarlierLayout
		}
		return nil
	}
}

// Sessions returns every owner's contexts that have a session.
func (s *Store) Sessions(ctx context.Context) ([]Session, error) {
	all, err := s.Contexts(ctx)
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, c := range all {
		if c.Ref != "" {
			out = append(out, Session{Owner: c.Owner, ContextID: c.ContextID, SessionID: c.Ref, LastActive: c.LastActive})
		}
	}
	return out, nil
}

// PutSession records the owner's context's session, replacing the one it had. A session with no owner is refused: it
// would belong to no agent.
func (s *Store) PutSession(ctx context.Context, ss Session) error {
	if ss.Owner == "" {
		return fmt.Errorf("put the session of context %s: it has no owner", ss.ContextID)
	}
	return s.PutContext(ctx, kitstore.Context{Owner: ss.Owner, ContextID: ss.ContextID, LastActive: ss.LastActive, Ref: ss.SessionID})
}

// TouchSession sets the last activity of the owner's context's session, while that session is still sessionID.
func (s *Store) TouchSession(ctx context.Context, owner, contextID, sessionID string, at time.Time) error {
	return s.TouchContextRef(ctx, owner, contextID, sessionID, at)
}

// ForgetSession is for an owner's context whose session, sessionID, CMA no longer has. It removes that session, if the
// context still has it, and deletes the owner's tasks of the context last updated before cutoff, with their message
// IDs: they belong to the lost session and can never run again. A task the context started after cutoff, in a new
// session, is kept. It is the kit's ForgetContext, which the kit's upkeep calls itself once the adapter has archived an
// idle context's session.
func (s *Store) ForgetSession(ctx context.Context, owner, contextID, sessionID string, cutoff time.Time) error {
	return s.ForgetContext(ctx, owner, contextID, sessionID, cutoff)
}

// ForgetPausedBefore deletes the owner's tasks paused on a question (input-required) and last updated before cutoff,
// with their message IDs, but those keep names. It is for an owner whose sessions were all let go of at cutoff (the
// owner was removed, or retired to another agent): an answer to a task paused in one of them must find no task. keep
// names the tasks whose answers already run in their sessions.
func (s *Store) ForgetPausedBefore(ctx context.Context, owner string, cutoff time.Time, keep ...a2a.TaskID) error {
	filter := `owner = ? AND state = ? AND updated_at < ?`
	args := []any{owner, string(a2a.TaskStateInputRequired), cutoff.UnixNano()}
	if len(keep) > 0 {
		filter += ` AND id NOT IN (?` + strings.Repeat(`, ?`, len(keep)-1) + `)`
		for _, id := range keep {
			args = append(args, string(id))
		}
	}
	if err := s.forgetPaused(ctx, filter, args...); err != nil {
		return fmt.Errorf("forget the owner's paused tasks: %w", err)
	}
	return nil
}

// ForgetPausedTask deletes the owner's task id, with its message IDs, while it is paused on a question
// (input-required). It is for a turn that paused in a session archived when the turn ended.
func (s *Store) ForgetPausedTask(ctx context.Context, owner string, id a2a.TaskID) error {
	if err := s.forgetPaused(ctx, `owner = ? AND id = ? AND state = ?`, owner, string(id), string(a2a.TaskStateInputRequired)); err != nil {
		return fmt.Errorf("forget paused task %s: %w", id, err)
	}
	return nil
}

// forgetPaused deletes the tasks filter selects, and their message IDs, in one write.
func (s *Store) forgetPaused(ctx context.Context, filter string, args ...any) error {
	return s.Write(ctx, func(q kitstore.Querier) error {
		if _, err := q.Exec(ctx, `DELETE FROM message_ids WHERE owner = ? AND task_id IN (SELECT id FROM a2a_tasks WHERE `+filter+`)`,
			append([]any{args[0]}, args...)...); err != nil {
			return err
		}
		_, err := q.Exec(ctx, `DELETE FROM a2a_tasks WHERE `+filter, args...)
		return err
	})
}
