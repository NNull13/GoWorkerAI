package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const pruneDeleteChunk = 500

// PruneEvents deletes ephemeral events belonging to succeeded, failed, or
// cancelled tasks using the same age and byte-budget rules as artifact pruning.
// When rows are deleted (and DryRun is false), it records one summary milestone
// event with kind artifact_pruned and runs PRAGMA incremental_vacuum.
func (s *Store) PruneEvents(ctx context.Context, opts storage.EventPruneOptions) (int64, error) {
	if opts.OlderThan < 0 {
		return 0, errors.New("older_than must not be negative")
	}
	if opts.MaxBytes < 0 {
		return 0, errors.New("max_bytes must not be negative")
	}
	if opts.OlderThan == 0 && opts.MaxBytes == 0 {
		return 0, nil
	}

	var picked prunedEvents
	err := s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		now := s.nowMillis()
		var err error
		if picked, err = pickEvents(ctx, tx, opts, now); err != nil || len(picked.seqs) == 0 || opts.DryRun {
			return false, err
		}
		if err := deleteEvents(ctx, tx, picked.seqs); err != nil {
			return false, err
		}
		payload, err := json.Marshal(eventsPrunedData{
			Scope: "events", EventsDeleted: int64(len(picked.seqs)), Bytes: picked.bytes, Reason: picked.reason(),
		})
		if err != nil {
			return false, err
		}
		return true, record(ctx, tx, 0, 0, 0, tasks.ArtifactPruned, payload, now)
	})
	if err != nil {
		return 0, err
	}
	deleted := int64(len(picked.seqs))
	if !opts.DryRun && deleted > 0 {
		// incremental_vacuum must run outside a write transaction.
		if _, err := s.db.ExecContext(ctx, "PRAGMA incremental_vacuum"); err != nil {
			return deleted, fmt.Errorf("incremental vacuum: %w", err)
		}
	}
	return deleted, nil
}

// prunedEvents is what a retention rule removes, and which rule picked it.
type prunedEvents struct {
	seqs            []int64
	bytes           int64
	byAge, byBudget bool
}

func (p prunedEvents) reason() string {
	switch {
	case p.byAge && p.byBudget:
		return "older_than+max_bytes"
	case p.byAge:
		return "older_than"
	default:
		return "max_bytes"
	}
}

// pickEvents finds the ephemeral events of ended tasks that are too old, and
// then the oldest ones until all ephemeral events fit the byte budget.
func pickEvents(ctx context.Context, tx *sql.Tx, opts storage.EventPruneOptions, now int64) (prunedEvents, error) {
	var remaining int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(octet_length(data)), 0) FROM events WHERE ephemeral = 1`).Scan(&remaining); err != nil {
		return prunedEvents{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT e.seq, e.created_at, octet_length(e.data)
			FROM events e
			JOIN tasks t ON t.id = e.task_id
			WHERE e.ephemeral = 1 AND t.status IN ('succeeded', 'failed', 'cancelled', 'rejected')
			ORDER BY e.created_at, e.seq`)
	if err != nil {
		return prunedEvents{}, err
	}
	defer rows.Close()
	type candidate struct{ seq, size int64 }
	var kept []candidate
	var picked prunedEvents
	pick := func(c candidate) {
		picked.seqs = append(picked.seqs, c.seq)
		picked.bytes += c.size
		remaining -= c.size
	}
	for rows.Next() {
		var c candidate
		var createdAt int64
		if err := rows.Scan(&c.seq, &createdAt, &c.size); err != nil {
			return prunedEvents{}, err
		}
		if opts.OlderThan > 0 && now-createdAt > opts.OlderThan.Milliseconds() {
			pick(c)
			picked.byAge = true
		} else {
			kept = append(kept, c)
		}
	}
	if err := rows.Err(); err != nil {
		return prunedEvents{}, err
	}
	for _, c := range kept {
		if opts.MaxBytes == 0 || remaining <= opts.MaxBytes {
			break
		}
		pick(c)
		picked.byBudget = true
	}
	return picked, nil
}

func deleteEvents(ctx context.Context, tx *sql.Tx, seqs []int64) error {
	for chunk := range slices.Chunk(seqs, pruneDeleteChunk) {
		args := make([]any, len(chunk))
		for i, seq := range chunk {
			args[i] = seq
		}
		placeholders := strings.Repeat("?,", len(chunk)-1) + "?"
		if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE seq IN (`+placeholders+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

type eventsPrunedData struct {
	Scope         string `json:"scope"`
	EventsDeleted int64  `json:"events_deleted"`
	Bytes         int64  `json:"bytes"`
	Reason        string `json:"reason"`
}
