package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver, for the fixture's connection

	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
	"github.com/agentkourier/agent-kourier/addons/kit/store/pgtest"
)

// A database an earlier build of the adapter wrote: testdata/main holds the migrations it ran, copied from that
// version's SQL, which kept each context's session in a table of the adapter's (context_sessions). This build keeps
// sessions as the kit's context refs and does not migrate that layout: the open fails with ErrEarlierLayout, before
// the kit's migrations, and leaves every table and row as it was.

// applyMain migrates a database as the earlier adapter did: each file of testdata/main/<engine> in its own statement,
// and its version in schema_migrations.
func applyMain(t *testing.T, engine string, exec func(query string, args ...any) error) {
	t.Helper()
	dir := filepath.Join("testdata", "main", engine)
	entries, err := os.ReadDir(dir) // sorted by name: the order the migrations ran in
	if err != nil {
		t.Fatal(err)
	}
	if err := exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version integer PRIMARY KEY, applied_at bigint NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i, e := range entries {
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := exec(string(body)); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		if err := exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (` + strconv.Itoa(i+1) + `, 0)`); err != nil {
			t.Fatal(err)
		}
	}
}

// seedMain writes the adapter's rows in the earlier layout: a task paused on a question, the message that started
// it, and its context's session.
func seedMain(t *testing.T, exec func(query string, args ...any) error, numbered bool) {
	t.Helper()
	raw, err := json.Marshal(&a2a.Task{ID: "t1", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO a2a_tasks (id, context_id, owner, version, state, status_at, updated_at, payload) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			[]any{"t1", "c1", "agent-kourier", 3, string(a2a.TaskStateInputRequired), nil, 42, string(raw)}},
		{`INSERT INTO message_ids (message_id, task_id, created_at) VALUES (?, ?, ?)`, []any{"m1", "t1", 42}},
		{`INSERT INTO context_sessions (context_id, session_id, last_active) VALUES (?, ?, ?)`, []any{"c1", "sesn_1", int64(42)}},
	} {
		query := row.query
		if numbered {
			query = pgPlaceholders(query)
		}
		if err := exec(query, row.args...); err != nil {
			t.Fatalf("%s: %v", row.query, err)
		}
	}
}

// pgPlaceholders numbers the ? placeholders of query for pgx.
func pgPlaceholders(query string) string {
	out, n := []rune{}, 0
	for _, r := range query {
		if r == '?' {
			n++
			out = append(out, []rune("$"+strconv.Itoa(n))...)
			continue
		}
		out = append(out, r)
	}
	return string(out)
}

// layout is a database's tables, each with its row count.
type layout map[string]int

// snapshot reads the layout of raw's database: the tables that tables lists, and the rows of each.
func snapshot(t *testing.T, raw *sql.DB, tables string) layout {
	t.Helper()
	out := layout{}
	for _, name := range tableNames(t, raw, tables) {
		var n int
		if err := raw.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM `+name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[name] = n
	}
	return out
}

func tableNames(t *testing.T, raw *sql.DB, tables string) []string {
	t.Helper()
	rows, err := raw.QueryContext(context.Background(), tables)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

// assertRefused checks that open refuses the earlier layout with ErrEarlierLayout, at each try, and changes nothing.
func assertRefused(t *testing.T, raw *sql.DB, tables string, open func() (*Store, error)) {
	t.Helper()
	before := snapshot(t, raw, tables)
	if before["a2a_tasks"] != 1 || before["message_ids"] != 1 {
		t.Fatalf("the earlier layout = %v, want its seeded rows", before)
	}
	for range 2 { // a restart finds it refused again
		s, err := open()
		if !errors.Is(err, ErrEarlierLayout) {
			if s != nil {
				_ = s.Close()
			}
			t.Fatalf("the open: %v, want ErrEarlierLayout", err)
		}
	}
	if after := snapshot(t, raw, tables); !maps.Equal(after, before) {
		t.Fatalf("the refused open changed the database: %v, was %v", after, before)
	}
}

// earlierLayouts are the earlier layouts the open refuses, each by the table it drops from the full one: the earlier
// builds' version table, schema_migrations, which this build never makes, is enough without context_sessions.
var earlierLayouts = []struct{ name, drop string }{
	{"the earlier layout", ""},
	{"without context_sessions", "context_sessions"},
}

func TestSQLiteRefusesAnEarlierLayout(t *testing.T) {
	for _, tc := range earlierLayouts {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cma.db")
			ctx := context.Background()
			raw, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = raw.Close() }()
			raw.SetMaxOpenConns(1)
			exec := func(query string, args ...any) error { _, err := raw.ExecContext(ctx, query, args...); return err }
			applyMain(t, "sqlite", exec)
			seedMain(t, exec, false)
			if tc.drop != "" {
				if err := exec(`DROP TABLE ` + tc.drop); err != nil {
					t.Fatal(err)
				}
			}
			assertRefused(t, raw, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`,
				func() (*Store, error) { return OpenSQLite(ctx, path, Options{}) })
		})
	}
}

func TestPostgresRefusesAnEarlierLayout(t *testing.T) {
	pgtest.DSN(t) // skips when there is no Postgres
	for _, tc := range earlierLayouts {
		t.Run(tc.name, func(t *testing.T) {
			dsn := pgtest.DSN(t)
			ctx := context.Background()
			raw, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = raw.Close() }()
			exec := func(query string, args ...any) error { _, err := raw.ExecContext(ctx, query, args...); return err }
			applyMain(t, "postgres", exec)
			seedMain(t, exec, true)
			if tc.drop != "" {
				if err := exec(`DROP TABLE ` + tc.drop); err != nil {
					t.Fatal(err)
				}
			}
			assertRefused(t, raw, `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() ORDER BY table_name`,
				func() (*Store, error) { return OpenPostgres(ctx, dsn, Options{}) })
		})
	}
}

// The previous release opens the kit's database with the same Prepare, which refuses schema_migrations and
// context_sessions, and applies no migration of the adapter's (oldOpen). This build records its migrations in a version
// table of its own, so the two open each other's databases: an upgrade applies the claims table and keeps the previous
// release's rows, and a rollback opens a database this build migrated, which this build, back again, finds as it left
// it.

// releases opens one database as this build (open) and as the previous release (oldOpen). On Postgres each takes the
// lease, as one holder, so that it may write.
type releases struct {
	open    func() (*Store, error)
	oldOpen func() (*kitstore.Store, error)
}

func sqliteReleases(t *testing.T) releases {
	path := filepath.Join(t.TempDir(), "cma.db")
	return releases{
		open: func() (*Store, error) { return OpenSQLite(context.Background(), path, Options{}) },
		oldOpen: func() (*kitstore.Store, error) {
			db, err := kitstore.OpenSQLite(context.Background(), path, kitstore.Options{Noun: noun, Prepare: refuseEarlierLayout(sqliteEarlierLayout)})
			if err != nil {
				return nil, err
			}
			return kitstore.NewStore(db, kitstore.TaskOptions{}), nil
		},
	}
}

func postgresReleases(t *testing.T) releases {
	dsn := pgtest.DSN(t)
	return releases{
		open: func() (*Store, error) {
			s, err := OpenPostgres(context.Background(), dsn, Options{})
			if err == nil {
				mustLead(t, s, "a", time.Hour)
			}
			return s, err
		},
		oldOpen: func() (*kitstore.Store, error) {
			db, err := kitstore.OpenPostgres(context.Background(), dsn, kitstore.Options{Noun: noun, MigrationLockKey: migrateLockKey,
				Prepare: refuseEarlierLayout(postgresEarlierLayout)})
			if err != nil {
				return nil, err
			}
			if _, ok, err := db.TryLead(context.Background(), "a", "http://a:8090", time.Hour); err != nil || !ok {
				_ = db.Close()
				return nil, fmt.Errorf("the previous release's TryLead: %v, %w", ok, err)
			}
			return kitstore.NewStore(db, kitstore.TaskOptions{}), nil
		},
	}
}

func TestSQLiteRollbackOpensThisBuildsDatabase(t *testing.T) { testRollback(t, sqliteReleases(t)) }

func TestPostgresRollbackOpensThisBuildsDatabase(t *testing.T) { testRollback(t, postgresReleases(t)) }

func TestSQLiteUpgradeFromThePreviousRelease(t *testing.T) { testUpgrade(t, sqliteReleases(t)) }

func TestPostgresUpgradeFromThePreviousRelease(t *testing.T) { testUpgrade(t, postgresReleases(t)) }

// claimsAre fails the test unless s holds the one claim of agent_1, by team-a.
func claimsAre(t *testing.T, s *Store, when string) {
	t.Helper()
	if got, err := s.Claims(context.Background()); err != nil || len(got) != 1 || got[0].ID != "agent_1" || got[0].Namespace != "team-a" {
		t.Fatalf("claims %s: %+v, %v; want agent_1's by team-a", when, got, err)
	}
}

func testRollback(t *testing.T, r releases) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s, err := r.open()
	if err != nil {
		t.Fatalf("the open: %v", err)
	}
	if _, err := s.Claim(ctx, ClaimAgent, "agent_1", "team-a", now); err != nil {
		t.Fatal(err)
	}
	versions := claimVersions(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	old, err := r.oldOpen()
	if err != nil {
		t.Fatalf("the previous release's open of this build's database: %v", err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := r.open()
	if err != nil {
		t.Fatalf("this build's open after the previous release's: %v", err)
	}
	defer func() { _ = again.Close() }()
	claimsAre(t, again, "after the round trip")
	if n := claimVersions(t, again); n != versions {
		t.Fatalf("%s has %d rows after a reopen, want the %d it had", versionTable, n, versions)
	}
}

// An upgrade: the previous release made the database and wrote a task and its context's session in it. This build
// opens it, applies its migrations, keeps those rows and takes a claim; the previous release then still opens it, and
// this build, back again, has lost nothing.
func testUpgrade(t *testing.T, r releases) {
	t.Helper()
	ctx := asKourier()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old, err := r.oldOpen()
	if err != nil {
		t.Fatalf("the previous release's open of a new database: %v", err)
	}
	if _, err := old.Create(ctx, &a2a.Task{ID: "t1", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}); err != nil {
		t.Fatal(err)
	}
	if err := old.PutContext(ctx, kitstore.Context{Owner: auth.Caller, ContextID: "c1", LastActive: now, Ref: "sesn_1"}); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	// kept checks that s has the previous release's task and session.
	kept := func(s *Store, when string) {
		t.Helper()
		if got, err := s.Get(ctx, "t1"); err != nil || got.Task.Status.State != a2a.TaskStateInputRequired {
			t.Fatalf("the previous release's task %s: %+v, %v", when, got, err)
		}
		if got, err := s.Sessions(ctx); err != nil || len(got) != 1 || got[0].SessionID != "sesn_1" || !got[0].LastActive.Equal(now) {
			t.Fatalf("the previous release's session %s: %+v, %v", when, got, err)
		}
	}

	s, err := r.open()
	if err != nil {
		t.Fatalf("this build's open of the previous release's database: %v", err)
	}
	if n := claimVersions(t, s); n == 0 {
		t.Fatalf("%s records no migration after the upgrade", versionTable)
	}
	kept(s, "after the upgrade")
	if holder, err := s.Claim(ctx, ClaimAgent, "agent_1", "team-a", now); err != nil || holder != "team-a" {
		t.Fatalf("a claim after the upgrade: %q, %v", holder, err)
	}
	versions := claimVersions(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	old, err = r.oldOpen()
	if err != nil {
		t.Fatalf("the previous release's open after the upgrade: %v", err)
	}
	if got, err := old.Get(ctx, "t1"); err != nil || got.Task.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("the previous release's task, read by it after the upgrade: %+v, %v", got, err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := r.open()
	if err != nil {
		t.Fatalf("this build's reopen after the previous release's: %v", err)
	}
	defer func() { _ = again.Close() }()
	kept(again, "after the round trip")
	claimsAre(t, again, "after the round trip")
	if n := claimVersions(t, again); n != versions {
		t.Fatalf("%s has %d rows after a reopen, want the %d it had", versionTable, n, versions)
	}
}
