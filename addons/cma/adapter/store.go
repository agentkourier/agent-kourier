package adapter

import (
	"context"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/agentkourier/agent-kourier/addons/cma/store"
	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
)

// Store is what the executor keeps across a restart beside the kit's task state: each owner's contexts' sessions.
// store.Store implements it on SQLite and Postgres.
type Store interface {
	// Sessions returns every owner's contexts that have a session.
	Sessions(ctx context.Context) ([]store.Session, error)
	// Contexts returns every owner's contexts, those with no session too.
	Contexts(ctx context.Context) ([]kitstore.Context, error)
	// PutSession records an owner's context's session, replacing the one it had.
	PutSession(ctx context.Context, s store.Session) error
	// TouchSession sets the last activity of an owner's context's session while it is still sessionID.
	TouchSession(ctx context.Context, owner, contextID, sessionID string, at time.Time) error
	// ForgetSession removes an owner's context's session that CMA no longer has, and its tasks last updated before
	// cutoff.
	ForgetSession(ctx context.Context, owner, contextID, sessionID string, cutoff time.Time) error
	// ForgetPausedBefore deletes an owner's tasks paused on a question and last updated before cutoff, but those keep
	// names.
	ForgetPausedBefore(ctx context.Context, owner string, cutoff time.Time, keep ...a2a.TaskID) error
	// ForgetPausedTask deletes an owner's task while it is paused on a question.
	ForgetPausedTask(ctx context.Context, owner string, id a2a.TaskID) error
}

var _ Store = (*store.Store)(nil)
