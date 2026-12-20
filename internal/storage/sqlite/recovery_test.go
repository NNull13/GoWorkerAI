package sqlite

import (
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/storage"
)

func TestRecoveryRetryRollback(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := t.Context()
	revision := publishTestRevision(t, s, "none", "{}")
	task := submitTestTask(t, s, revision)
	if _, err := s.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_reconciled BEFORE INSERT ON events WHEN NEW.kind = 'reconciled' BEGIN SELECT RAISE(ABORT, 'failed audit'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconcile(ctx, task.ID, "retry", nil); err == nil {
		t.Fatal("retry succeeded despite audit failure")
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("retry was not rolled back: %+v, %v", list, err)
	}
	if err := s.ResumeRecovery(ctx, false); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("resume after rollback: %v", err)
	}
}
