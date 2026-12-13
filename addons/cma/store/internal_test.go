package store

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"

	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
	"github.com/agentkourier/agent-kourier/addons/kit/store/pgtest"
	"github.com/agentkourier/agent-kourier/addons/kit/store/sqlitetest"
)

func openSQLite(t *testing.T, path string) *Store {
	t.Helper()
	s, err := OpenSQLite(context.Background(), path, Options{})
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// asKourier is a context whose call runs as the legacy agent's caller, as the caller check runs its calls.
func asKourier() context.Context {
	ctx, callCtx := a2asrv.NewCallContext(context.Background(), nil)
	callCtx.User = a2asrv.NewAuthenticatedUser(auth.Caller, nil)
	return ctx
}

// The kit's SQLite store, under the adapter's driver and in its words.
func TestKitSQLite(t *testing.T) {
	sqlitetest.Run(t, noun)
}

// errFenced stands for a deposed leader's refusal.
var errFenced = errors.New("fenced")

// Every write goes through Write, so the fence sees it: with a fence that refuses, every write fails and changes
// nothing. A leader's epoch check (on Postgres) relies on this.
func TestEveryWriteIsFenced(t *testing.T) {
	s := openSQLite(t, filepath.Join(t.TempDir(), "cma.db"))
	testEveryWriteIsFenced(t, s)
}

func testEveryWriteIsFenced(t *testing.T, s *Store) {
	t.Helper()
	ctx := asKourier()
	seed := &a2a.Task{ID: "t1", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}
	if _, err := s.Create(ctx, seed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, ClaimAgent, "agent_1", "team-a", time.Now()); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	calls := 0
	kitstore.SetFenceForTest(s.DB, func(context.Context, kitstore.Querier) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return errFenced
	})
	defer kitstore.SetFenceForTest(s.DB, nil)
	future := time.Now().Add(time.Hour)
	writes := map[string]func() error{
		"Create": func() error {
			_, err := s.Create(ctx, &a2a.Task{ID: "t2", ContextID: "c1"})
			return err
		},
		"Update": func() error {
			_, err := s.Update(ctx, &taskstore.UpdateRequest{Task: seed, PrevVersion: 1})
			return err
		},
		"SettleInterrupted":   func() error { _, err := s.SettleInterrupted(ctx, "interrupted"); return err },
		"DeleteSettledBefore": func() error { _, err := s.DeleteSettledBefore(ctx, future); return err },
		"PutSession": func() error {
			return s.PutSession(ctx, Session{Owner: auth.Caller, ContextID: "c1", SessionID: "sesn_1"})
		},
		"TouchSession":       func() error { return s.TouchSession(ctx, auth.Caller, "c1", "sesn_1", future) },
		"ForgetSession":      func() error { return s.ForgetSession(ctx, auth.Caller, "c1", "sesn_1", future) },
		"ForgetPausedBefore": func() error { return s.ForgetPausedBefore(ctx, auth.Caller, future, "t2") },
		"ForgetPausedTask":   func() error { return s.ForgetPausedTask(ctx, auth.Caller, "t1") },
		"Claim": func() error {
			_, err := s.Claim(ctx, ClaimAgent, "agent_2", "team-a", future)
			return err
		},
		"LapseClaims": func() error { _, err := s.LapseClaims(ctx, ClaimAgent, future); return err },
	}
	for name, write := range writes {
		if err := write(); !errors.Is(err, errFenced) {
			t.Errorf("%s: %v, want the fence's error", name, err)
		}
	}
	if calls != len(writes) {
		t.Errorf("the fence ran %d times for %d writes", calls, len(writes))
	}
	kitstore.SetFenceForTest(s.DB, nil)
	got, err := s.Get(ctx, "t1")
	if err != nil || got.Version != 1 {
		t.Fatalf("a fenced write changed the store: %+v, %v", got, err)
	}
	if _, err := s.Get(ctx, "t2"); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("a fenced Create stored its task: %v", err)
	}
	if claims, err := s.Claims(ctx); err != nil || len(claims) != 1 || claims[0].ID != "agent_1" {
		t.Fatalf("fenced claim writes changed the claims: %+v, %v", claims, err)
	}
}

// The two backends' migrations are one list: the same files, translated, and none holds a ?, which the Postgres
// querier would number.
func TestMigrationsInStep(t *testing.T) {
	names := func(dir string) []string {
		t.Helper()
		entries, err := fs.ReadDir(migrationFiles, dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			body, err := fs.ReadFile(migrationFiles, dir+"/"+e.Name())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), "?") {
				t.Errorf("%s/%s holds a ?, which the Postgres querier would take for a placeholder", dir, e.Name())
			}
			out = append(out, e.Name())
		}
		return out
	}
	sq, pg := names("migrations/sqlite"), names("migrations/postgres")
	if len(sq) == 0 || !slices.Equal(sq, pg) {
		t.Fatalf("sqlite's migrations %v, postgres's %v: want the same files", sq, pg)
	}
}

// claimVersions counts the migrations the store has recorded in its own version table on s's database.
func claimVersions(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.Reader().QueryRow(context.Background(), `SELECT COUNT(*) FROM `+versionTable).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func openPostgres(t *testing.T, dsn string) *Store {
	t.Helper()
	s, err := OpenPostgres(context.Background(), dsn, Options{})
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestPostgresWritesAreFenced(t *testing.T) {
	s := openPostgres(t, pgtest.DSN(t))
	mustLead(t, s, "a", time.Hour)
	testEveryWriteIsFenced(t, s)
}

// kitMigrations counts the migrations the kit has recorded on s's database.
func kitMigrations(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.Reader().QueryRow(context.Background(), `SELECT COUNT(*) FROM kit_schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Replicas that start together on an empty database each apply the migrations once between them.
func TestPostgresReplicasMigrateTogether(t *testing.T) {
	dsn := pgtest.DSN(t)
	const replicas = 4
	errs := make(chan error, replicas)
	stores := make(chan *Store, replicas)
	for range replicas {
		go func() {
			s, err := OpenPostgres(context.Background(), dsn, Options{})
			errs <- err
			stores <- s
		}()
	}
	for range replicas {
		if err := <-errs; err != nil {
			t.Errorf("OpenPostgres: %v", err)
		}
		if s := <-stores; s != nil {
			t.Cleanup(func() { _ = s.Close() })
		}
	}
	shared, alone := openPostgres(t, dsn), openPostgres(t, pgtest.DSN(t))
	if got, want := kitMigrations(t, shared), kitMigrations(t, alone); got != want {
		t.Fatalf("kit_schema_migrations has %d rows, want the %d one store records", got, want)
	}
	if got, want := claimVersions(t, shared), claimVersions(t, alone); got != want || got == 0 {
		t.Fatalf("%s has %d rows, want the %d one store records", versionTable, got, want)
	}
}

func TestPostgresErrorsHideTheDSN(t *testing.T) {
	const secret = "fake-password-do-not-print"
	for _, dsn := range []string{"postgres://u:" + secret + "@[::1:5432/db", "host=127.0.0.1 port=1 user=u password=" + secret + " connect_timeout=1"} {
		_, err := OpenPostgres(context.Background(), dsn, Options{})
		if err == nil {
			t.Fatal("OpenPostgres accepted it")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the error shows the password: %v", err)
		}
	}
}
