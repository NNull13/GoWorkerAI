package sqlite

import (
	"bytes"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// schemaV8 is the schema of version 8, the baseline that migrations upgrade.
//
//go:embed testdata/schema_v8.sql
var schemaV8 string

// execRaw runs statements on path through a plain connection.
func execRaw(t *testing.T, path, statements string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.ExecContext(t.Context(), statements); err != nil {
		t.Fatal(err)
	}
}

// queryInt returns the integer result of query on path through a plain connection.
func queryInt(t *testing.T, path, query string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err = db.QueryRowContext(t.Context(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// createStore creates a closed store at path with the current schema.
func createStore(t *testing.T, path string) {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
}

// withSteps returns the real migrations followed by extra ones for later versions.
func withSteps(extra ...string) []string { return append(slices.Clone(migrations), extra...) }

// schemaOf returns the entries of sqlite_master on path with their SQL
// normalized: identifier quotes removed and whitespace collapsed.
func schemaOf(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(t.Context(), "SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var entries []string
	for rows.Next() {
		var kind, name, table, statement string
		if err = rows.Scan(&kind, &name, &table, &statement); err != nil {
			t.Fatal(err)
		}
		normalized := strings.Join(strings.Fields(strings.ReplaceAll(statement, `"`, "")), " ")
		entries = append(entries, kind+" "+name+" "+table+": "+normalized)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestMigrationsReproduceFreshSchema(t *testing.T) {
	dir := t.TempDir()
	upgraded := filepath.Join(dir, "upgraded.sqlite")
	execRaw(t, upgraded, schemaV8+"\nINSERT INTO hub_state (id, updated_at) VALUES (1, 0);\nPRAGMA application_id = 1196900681;\nPRAGMA user_version = 8;")
	createStore(t, upgraded)
	fresh := filepath.Join(dir, "fresh.sqlite")
	createStore(t, fresh)

	if got, want := queryInt(t, upgraded, "PRAGMA user_version"), queryInt(t, fresh, "PRAGMA user_version"); got != want {
		t.Fatalf("upgraded user_version = %d, fresh = %d: add a migration for the new schema version", got, want)
	}
	got, want := schemaOf(t, upgraded), schemaOf(t, fresh)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("upgraded schema differs from a fresh one: add a migration for the change\nupgraded:\n%s\nfresh:\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestOpenAppliesStepsInOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	createStore(t, path)
	s, err := open(path, withSteps("CREATE TABLE m (n INTEGER)", "INSERT INTO m VALUES (1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var version, rowCount, foreignKeys int
	if err = s.db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM m").Scan(&rowCount); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion+2 || rowCount != 1 || foreignKeys != 1 {
		t.Fatalf("user_version = %d, rows = %d, foreign_keys = %d; want %d, 1, 1", version, rowCount, foreignKeys, schemaVersion+2)
	}
}

func TestOpenResumesAfterFailedStep(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		failedStep string
	}{
		{name: "statement error", failedStep: "INSERT INTO missing VALUES (1)"},
		{name: "foreign key violation", failedStep: "INSERT INTO attempts (task_id, attempt_no, first_step, opened_at) VALUES (999, 1, 0, 0)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "state.sqlite")
			createStore(t, path)
			first := "CREATE TABLE m (n INTEGER)"
			if _, err := open(path, withSteps(first, tt.failedStep)); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("upgrade state store from version %d", schemaVersion+1)) {
				t.Fatalf("open error = %v, want the second step to fail", err)
			}
			if version := queryInt(t, path, "PRAGMA user_version"); version != schemaVersion+1 {
				t.Fatalf("user_version after failure = %d, want %d", version, schemaVersion+1)
			}
			if orphans := queryInt(t, path, "SELECT COUNT(*) FROM attempts"); orphans != 0 {
				t.Fatalf("attempts after failure = %d, want 0", orphans)
			}

			s, err := open(path, withSteps(first, "INSERT INTO m VALUES (1)"))
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			defer func() { _ = s.Close() }()
			publishTestRevision(t, s, `{"v":"retry"}`)
			if rowCount := queryInt(t, path, "SELECT COUNT(*) FROM m"); rowCount != 1 {
				t.Fatalf("rows in m = %d, want 1", rowCount)
			}
		})
	}
}

func TestOpenRefusesUnsupportedVersionUntouched(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		version int
		wantErr string
	}{
		{name: "development build", version: baselineVersion - 1, wantErr: errUnsupportedSchema},
		{name: "newer build", version: schemaVersion + 1, wantErr: fmt.Sprintf(errNewerSchema, schemaVersion+1, schemaVersion)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "state.sqlite")
			createStore(t, path)
			execRaw(t, path, fmt.Sprintf("PRAGMA user_version = %d", tt.version))
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = Open(path); err == nil || err.Error() != tt.wantErr {
				t.Fatalf("open error = %v, want %q", err, tt.wantErr)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("refused database was modified")
			}
			if backups, _ := filepath.Glob(path + ".v*"); len(backups) != 0 {
				t.Fatalf("refused database was backed up: %v", backups)
			}
		})
	}
}

func TestOpenNamesTheCopyToGoBackTo(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	createStore(t, path)
	execRaw(t, path, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion+1))
	copied := upgradeCopy(path, schemaVersion)
	if err := os.WriteFile(copied, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "copy "+copied) {
		t.Fatalf("open error = %v, want the copy named", err)
	}
}

func TestOpenBacksUpBeforeUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	createStore(t, path)
	s, err := open(path, withSteps("CREATE TABLE m (n INTEGER)"))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	backupPath := fmt.Sprintf("%s.v%d.bak", path, schemaVersion)
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("backup mode = %o, want 0600", mode)
	}
	if version := queryInt(t, backupPath, "PRAGMA user_version"); version != schemaVersion {
		t.Fatalf("backup user_version = %d, want %d", version, schemaVersion)
	}
	if tables := queryInt(t, backupPath, "SELECT COUNT(*) FROM sqlite_master WHERE name IN ('m', 'tasks')"); tables != 1 {
		t.Fatalf("backup has %d of tables m and tasks, want only tasks", tables)
	}
	if _, err = os.Stat(backupPath + ".partial"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("partial backup left behind: %v", err)
	}

	// A second upgrade from the same version keeps the existing backup.
	execRaw(t, path, fmt.Sprintf("DROP TABLE m; PRAGMA user_version = %d", schemaVersion))
	if err = os.WriteFile(backupPath, []byte("earlier backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err = open(path, withSteps("CREATE TABLE m (n INTEGER)"))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadFile(backupPath)
	if err != nil || string(kept) != "earlier backup" {
		t.Fatalf("existing backup = %q, %v; want it kept", kept, err)
	}
}

func TestOpenStepRebuildsTableWithNewCheck(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s := openTestStore(t, path)
	revision := publishTestRevision(t, s, `{"v":"rebuild"}`)
	task, err := s.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: testHash("rebuild")})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}

	rebuild := `CREATE TABLE revisions_new (
	id         TEXT    PRIMARY KEY CHECK (length(id) = 64),
	data       TEXT    NOT NULL CHECK (json_valid(data) AND octet_length(data) <= 2097152),
	created_at INTEGER NOT NULL CHECK (created_at > 0)
) STRICT;
INSERT INTO revisions_new (id, data, created_at) SELECT id, data, created_at FROM revisions;
DROP TABLE revisions;
ALTER TABLE revisions_new RENAME TO revisions;`
	s, err = open(path, withSteps(rebuild))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	active, err := s.Active(ctx)
	if err != nil || active.ID != revision.ID {
		t.Fatalf("active revision = %q, %v; want %q", active.ID, err, revision.ID)
	}
	got, err := s.Get(ctx, task.ID)
	if err != nil || got.Revision != revision.ID {
		t.Fatalf("task revision = %q, %v; want %q", got.Revision, err, revision.ID)
	}
	if _, err = s.db.ExecContext(ctx, "UPDATE tasks SET revision_id = ?", testHash("missing")); err == nil {
		t.Fatal("foreign key from tasks to revisions is not enforced after the rebuild")
	}
	if _, err = s.db.ExecContext(ctx, "INSERT INTO revisions (id, data, created_at) VALUES (?, '{}', 0)", testHash("zero")); err == nil {
		t.Fatal("new CHECK on revisions is not enforced")
	}
}

func TestUpgradeFromVersion9KeepsDataAndReshapesActors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	// Version 9 is the baseline plus the first migration.
	execRaw(t, path, schemaV8+"\nINSERT INTO hub_state (id, updated_at) VALUES (1, 0);\n"+migrations[0]+`;
INSERT INTO revisions (id, data, created_at) VALUES ('`+testHash("rev")+`', '{"v":9}', 1);
UPDATE hub_state SET active_revision_id = '`+testHash("rev")+`';
INSERT INTO events (kind, data, created_at) VALUES
	('approval_forced', '{"approval_id":"ap_0001","actor":"operator"}', 1),
	('delivered', '{"into":"main","actor":"auto"}', 1),
	('delivered', '{"into":"main"}', 1),
	('trigger_error', '{"actor":"someone"}', 1);
PRAGMA application_id = 1196900681;
PRAGMA user_version = 9;`)
	s := openTestStore(t, path)
	if active, err := s.Active(t.Context()); err != nil || active.ID != testHash("rev") {
		t.Fatalf("active revision = %+v, %v", active, err)
	}
	events, err := s.EventsAfter(t.Context(), 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"approval_id":"ap_0001","actor":{"kind":"operator"}}`, `{"into":"main","actor":{"kind":"auto"}}`,
		`{"into":"main"}`, `{"actor":"someone"}`,
	}
	if len(events) != len(want) {
		t.Fatalf("events = %+v", events)
	}
	for i, event := range events {
		if string(event.Data) != want[i] {
			t.Errorf("event %d = %s, want %s", i, event.Data, want[i])
		}
	}
	if tokens, err := s.Tokens(t.Context()); err != nil || len(tokens) != 0 {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
}

// dumpTables returns every row of the tables that hold tasks and what refers to them.
func dumpTables(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var dump []string
	for _, table := range []string{"tasks", "attempts", "slots", "events", "approvals", "sqlite_sequence"} {
		rows, err := db.QueryContext(t.Context(), "SELECT * FROM "+table+" ORDER BY 1, 2")
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values, fields := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				fields[i] = &values[i]
			}
			if err := rows.Scan(fields...); err != nil {
				t.Fatal(err)
			}
			dump = append(dump, fmt.Sprintf("%s %v", table, values))
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return dump
}

func TestUpgradeFromVersion11KeepsEveryTask(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	execRaw(t, path, schemaV8+"\nINSERT INTO hub_state (id, updated_at) VALUES (1, 0);\nPRAGMA application_id = 1196900681;\nPRAGMA user_version = 8;")
	// The queries of this build need the columns of later versions, which go away below.
	old, err := open(path, append(slices.Clone(migrations[:3]), migrations[4]))
	if err != nil {
		t.Fatal(err)
	}
	revision, err := old.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 9, MaxParallel: map[string]int{"repo": 9}})
	if err != nil {
		t.Fatal(err)
	}
	claim := func(request storage.Request) tasks.Task {
		t.Helper()
		request.Workflow, request.Project, request.Signature = "demo", "repo", testHash("request")
		if _, err := old.Submit(ctx, revision.ID, request); err != nil {
			t.Fatal(err)
		}
		task, err := old.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	done := claim(storage.Request{Key: "first"})
	check(old.Advance(ctx, done.ID, done.AttemptID, storage.StepCompletion{Evidence: []byte(`{}`)}))
	check(old.Finish(ctx, done.ID, done.AttemptID, tasks.Succeeded, "", tasks.Delivery{Branch: "b", Commit: "c"}))
	child := claim(storage.Request{ParentTaskID: done.ID, BaseTaskID: done.ID, Mailbox: true, Source: "agent", Inputs: []byte(`{"n":1}`)})
	session := "s"
	check(old.Advance(ctx, child.ID, child.AttemptID, storage.StepCompletion{Evidence: []byte(`{}`), ReviseSession: &session}))
	check(old.PauseTask(ctx, child.ID, child.AttemptID, time.Unix(1000, 0), "fake:1", tasks.PauseProviderLimit))
	gate := claim(storage.Request{})
	check(old.PauseApproval(ctx, gate.ID, gate.AttemptID, storage.Gate{Hash: testHash("s"), Subject: []byte(`{}`), Expires: time.Now().Add(time.Hour), MaxRevisions: 2}))
	failed := claim(storage.Request{})
	check(old.Finish(ctx, failed.ID, failed.AttemptID, tasks.Failed, "why", tasks.Delivery{}))
	check(old.Handle(ctx, failed.ID, "seen"))
	claim(storage.Request{}) // Still running when the daemon is upgraded.
	check(old.Close())
	// The highest ID was used by a task that is gone.
	execRaw(t, path, "UPDATE sqlite_sequence SET seq = 40 WHERE name = 'tasks'")
	before := dumpTables(t, path)
	execRaw(t, path, "ALTER TABLE tasks DROP COLUMN acceptance;\nPRAGMA user_version = 11")

	s := openTestStore(t, path)
	check(s.Close())
	if after := dumpTables(t, path); !slices.Equal(after, before) {
		t.Fatalf("after the upgrade:\n%s\nbefore:\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
	}
	again := openTestStore(t, path)
	task, err := again.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testHash("new")})
	if err != nil || task.ID != "t_0041" {
		t.Fatalf("new task = %+v, %v, want an ID that was never used", task, err)
	}
}
