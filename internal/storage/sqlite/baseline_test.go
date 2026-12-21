package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestBootstrapPragmasFileModeAndUnsupportedVersion(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s := openTestStore(t, path)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("file mode = %o, want 0600", mode)
	}

	var appID, version, autoVacuum, synchronous int
	var journalMode string
	if err := s.db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&autoVacuum); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous); err != nil {
		t.Fatal(err)
	}
	if appID != 1196900681 || version != 2 || autoVacuum != 2 || journalMode != "wal" || synchronous != 1 {
		t.Fatalf("pragmas: appID=%d version=%d auto_vacuum=%d journal_mode=%q synchronous=%d",
			appID, version, autoVacuum, journalMode, synchronous)
	}

	oldPath := filepath.Join(t.TempDir(), "old.sqlite")
	raw, err := sql.Open("sqlite", oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "PRAGMA application_id = 1196900681; PRAGMA user_version = 1; CREATE TABLE old_state (id INTEGER)"); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(oldPath)
	if err == nil || !strings.Contains(err.Error(), "state store schema is not supported: move the state directory aside and start again") {
		t.Fatalf("unsupported schema error = %v", err)
	}
}

func TestExplainQueryPlansUseADRIndexes(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	plans := []struct {
		name  string
		query string
		index string
		args  []any
	}{
		{
			name: "Claim",
			query: `SELECT ` + taskColumns + ` ` + taskFrom + `
				WHERE t.status IN ('ready', 'queued')
				AND (t.status = 'ready' OR NOT EXISTS (
					SELECT 1 FROM tasks unfinished WHERE unfinished.project = t.project
					AND unfinished.status IN ('running', 'cancelling', 'awaiting_approval', 'ready', 'paused_quota')
				)) ORDER BY t.status = 'ready' DESC, t.id LIMIT 1`,
			index: "tasks_dispatch",
		},
		{
			name:  "DuePaused",
			query: "SELECT " + taskColumns + " FROM tasks t INDEXED BY tasks_due_paused LEFT JOIN slots sl ON sl.task_id = t.id WHERE t.status = 'paused_quota' AND t.resume_at <= ? ORDER BY t.resume_at, t.id",
			index: "tasks_due_paused",
			args:  []any{int64(1000)},
		},
		{
			name:  "Expire",
			query: "SELECT " + approvalColumns + " FROM approvals WHERE state = 'pending' AND expires_at <= ?",
			index: "approvals_expiry",
			args:  []any{int64(1000)},
		},
		{
			name:  "ApprovalRevisionCount",
			query: "SELECT " + approvalColumns + " FROM approvals WHERE id = ?",
			index: "approvals_gate",
			args:  []any{int64(1)},
		},
		{
			name:  "RestoreMilestones",
			query: "SELECT seq, kind, step, data, created_at FROM events WHERE task_id = ? AND ephemeral = 0 AND kind IN (?) ORDER BY seq",
			index: "events_milestones",
			args:  []any{int64(1), "step_completed"},
		},
		{
			name:  "UsageSince",
			query: "SELECT u.task_id, a.attempt_no, u.profile, u.provider FROM step_usage u JOIN attempts a ON a.id = u.attempt_id WHERE u.started_at >= ? GROUP BY u.task_id, a.attempt_no, u.profile, u.provider",
			index: "step_usage_started",
			args:  []any{int64(1000)},
		},
	}

	for _, p := range plans {
		t.Run(p.name, func(t *testing.T) {
			rows, err := s.readDB.QueryContext(ctx, "EXPLAIN QUERY PLAN "+p.query, p.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var details []string
			found := false
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					t.Fatal(err)
				}
				details = append(details, detail)
				if strings.Contains(detail, p.index) {
					found = true
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !found {
				t.Fatalf("plan for %s does not use index %s; got: %s", p.name, p.index, strings.Join(details, " | "))
			}
		})
	}
}

func TestSlotsAllocationAndProjectSerialization(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "none", "{}")
	a1 := submitProjectTask(t, s, rev, "proj-a")
	a2 := submitProjectTask(t, s, rev, "proj-a")
	b1 := submitProjectTask(t, s, rev, "proj-b")

	c1, err := s.Claim(ctx)
	if err != nil || c1.ID != a1.ID {
		t.Fatalf("claim 1 = %+v, %v", c1, err)
	}
	var slotID int
	if err := s.db.QueryRowContext(ctx, "SELECT slot_id FROM slots WHERE task_id = ?", c1.Seq).Scan(&slotID); err != nil || slotID != 1 {
		t.Fatalf("slot_id = %d, %v", slotID, err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("second claim with max_slots=1 = %v", err)
	}
	if err := s.Finish(ctx, c1.ID, c1.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	var slotCount int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM slots").Scan(&slotCount); err != nil || slotCount != 0 {
		t.Fatalf("slots after finish = %d, %v", slotCount, err)
	}

	if _, err := s.db.ExecContext(ctx, "UPDATE hub_state SET max_slots = 2"); err != nil {
		t.Fatal(err)
	}
	c2, err := s.Claim(ctx)
	if err != nil || c2.ID != a2.ID {
		t.Fatalf("claim a2 = %+v, %v", c2, err)
	}
	c3, err := s.Claim(ctx)
	if err != nil || c3.ID != b1.ID {
		t.Fatalf("claim b1 = %+v, %v", c3, err)
	}
	a3 := submitProjectTask(t, s, rev, "proj-a")
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("claim with slots full = %v", err)
	}
	if err := s.Finish(ctx, c3.ID, c3.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	// Slot 2 is free, but proj-a still has a2 running, so a3 must not claim.
	if _, err := s.Claim(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("same-project task claimed while sibling running: %v (a3=%s)", err, a3.ID)
	}
}

func TestCheckBackstops(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	rev := publishTestRevision(t, s, "none", "{}")
	task := submitTestTask(t, s, rev)

	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET resume_at = 12345 WHERE id = ?", task.Seq); err == nil {
		t.Fatal("CHECK allowed resume_at on queued task")
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status = 'succeeded', finished_at = NULL WHERE id = ?", task.Seq); err == nil {
		t.Fatal("CHECK allowed terminal status without finished_at")
	}
}

func TestIDCodecOrderingAndMalformed(t *testing.T) {
	if got := formatID(taskPrefix, 1); got != "t_0001" {
		t.Fatalf("formatID(1) = %q", got)
	}
	if got := formatID(taskPrefix, 10000); got != "t_10000" {
		t.Fatalf("formatID(10000) = %q", got)
	}
	n1, err := parseID(taskPrefix, "t_0001")
	if err != nil || n1 != 1 {
		t.Fatalf("parseID(t_0001) = %d, %v", n1, err)
	}
	n2, err := parseID(taskPrefix, "t_10000")
	if err != nil || n2 != 10000 || n1 >= n2 {
		t.Fatalf("parseID(t_10000) = %d, %v (expected > %d)", n2, err, n1)
	}
	for _, bad := range []string{"", "t_", "t_0", "t_-1", "t_abc", "ap_0001", "t_0001x", " t_0001", "t_0001 "} {
		if _, err := parseID(taskPrefix, bad); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("parseID(%q) error = %v, want ErrNotFound", bad, err)
		}
	}

	s := openTestStore(t, ":memory:")
	if _, err := s.Get(t.Context(), "not-an-id"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Get malformed id = %v, want ErrNotFound", err)
	}
	if _, err := s.Approval(t.Context(), "t_0001"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Approval malformed id = %v, want ErrNotFound", err)
	}
}

func TestEphemeralEventsAndReconciledAt(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s := openTestStore(t, ":memory:")
	s.SetClock(func() time.Time { return now })
	rev := publishTestRevision(t, s, "none", "{}")
	task := submitTestTask(t, s, rev)
	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = s.RecordAgentEvents(ctx, task.ID, claimed.AttemptID, []tasks.Event{
		{Kind: tasks.AgentMessage, Data: json.RawMessage(`{"text":"hi"}`)},
		{Kind: tasks.AgentToolCall, Data: json.RawMessage(`{}`)},
		{Kind: tasks.AgentToolResult, Data: json.RawMessage(`{}`)},
		{Kind: tasks.AgentFileChange, Data: json.RawMessage(`{}`)},
		{Kind: tasks.AgentUsage, Data: json.RawMessage(`{}`)},
		{Kind: tasks.AgentNote, Data: json.RawMessage(`{}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.readDB.QueryContext(ctx, "SELECT kind, ephemeral, attempt_id FROM events WHERE task_id = ? ORDER BY seq", task.Seq)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind tasks.EventKind
		var eph int
		var attemptID sql.NullInt64
		if err := rows.Scan(&kind, &eph, &attemptID); err != nil {
			t.Fatal(err)
		}
		switch kind {
		case tasks.AgentMessage, tasks.AgentToolCall, tasks.AgentToolResult, tasks.AgentFileChange, tasks.AgentUsage:
			if eph != 1 || !attemptID.Valid {
				t.Errorf("kind %s: ephemeral=%d attempt_id=%+v", kind, eph, attemptID)
			}
		default:
			if eph != 0 {
				t.Errorf("kind %s: ephemeral=%d, want 0", kind, eph)
			}
		}
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconcile(ctx, task.ID, "keep", nil); err != nil {
		t.Fatal(err)
	}
	var reconciledAt sql.NullInt64
	if err := s.readDB.QueryRowContext(ctx, "SELECT reconciled_at FROM tasks WHERE id = ?", task.Seq).Scan(&reconciledAt); err != nil {
		t.Fatal(err)
	}
	if !reconciledAt.Valid || reconciledAt.Int64 != now.UnixMilli() {
		t.Fatalf("reconciled_at = %+v, want %d", reconciledAt, now.UnixMilli())
	}
}
