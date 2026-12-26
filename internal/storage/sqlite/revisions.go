package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Publish activates an immutable snapshot and its dispatch limits if the current revision matches expected.
// The value "none" requires that no revision is active.
func (s *Store) Publish(ctx context.Context, expected string, data []byte, limits storage.DispatchLimits) (tasks.Revision, error) {
	if len(data) > maxRevisionBytes {
		return tasks.Revision{}, errors.New("revision data exceeds 2 MiB")
	}
	if !json.Valid(data) {
		return tasks.Revision{}, errors.New("revision data must be valid JSON")
	}
	digest := sha256.Sum256(data)
	revision := tasks.Revision{ID: hex.EncodeToString(digest[:]), Data: data}
	if expected == "none" {
		expected = ""
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var active string
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(active_revision_id, '') FROM hub_state").Scan(&active); err != nil {
			return err
		}
		if active != expected {
			return fmt.Errorf("%w: expected revision %q, active revision %q", storage.ErrConflict, expected, active)
		}
		if err := replaceDispatchLimits(ctx, tx, limits); err != nil {
			return err
		}
		now := s.nowMillis()
		if err := syncTriggers(ctx, tx, limits.Triggers, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO revisions (id, data, created_at)
			VALUES (?, ?, ?) ON CONFLICT (id) DO NOTHING`, revision.ID, string(data), now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE hub_state SET active_revision_id = ?, max_slots = ?, updated_at = ?", revision.ID, limits.MaxSlots, now); err != nil {
			return err
		}
		if err := recordFields(ctx, tx, 0, 0, 0, tasks.ConfigPublished, map[string]string{"revision": revision.ID}, now); err != nil {
			return err
		}
		for _, move := range limits.Repins {
			task, readErr := getTask(ctx, tx, move.Task.Seq)
			if readErr != nil {
				return readErr
			}
			if task.Status.Terminal() || task.Status == tasks.Cancelling {
				continue
			}
			if task.Revision != move.Task.Revision || task.Step != move.Task.Step || task.Status != move.Task.Status || task.Reason != move.Task.Reason {
				return storage.ErrRepinStale
			}
			if move.Conflict != "" {
				if revision.RepinConflicts == nil {
					revision.RepinConflicts = map[string]string{}
				}
				revision.RepinConflicts[task.ID] = move.Conflict
				continue
			}
			if task.Status == tasks.AwaitingApproval || task.Status == tasks.Ready {
				if err := reopenGate(ctx, tx, task, now); err != nil {
					return err
				}
			}
			wake := task.CanRepin() && (move.Wake || task.Reason == tasks.PauseConfigChanged)
			if err := repinTask(ctx, tx, task, revision.ID, wake, move.Quotas, now); err != nil {
				return err
			}
			revision.Repinned = append(revision.Repinned, task.ID)
		}
		return nil
	})
	if err != nil {
		return tasks.Revision{}, err
	}
	return revision, nil
}

func replaceDispatchLimits(ctx context.Context, tx *sql.Tx, limits storage.DispatchLimits) error {
	var highestSlot int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(slot_id), 0) FROM slots").Scan(&highestSlot); err != nil {
		return err
	}
	if limits.MaxSlots < highestSlot {
		return fmt.Errorf("%w: max_slots %d is below leased slot %d", storage.ErrConflict, limits.MaxSlots, highestSlot)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM project_dispatch_limits"); err != nil {
		return err
	}
	for project, limit := range limits.MaxParallel {
		if _, err := tx.ExecContext(ctx, "INSERT INTO project_dispatch_limits (project, max_parallel) VALUES (?, ?)", project, limit); err != nil {
			return err
		}
	}

	// Check all reservations, including projects removed from the manifest.
	var project string
	var limit, reservations int
	err := tx.QueryRowContext(ctx, `SELECT t.project, COALESCE(p.max_parallel, 1), COUNT(*)
		FROM tasks t LEFT JOIN project_dispatch_limits p ON p.project = t.project
		WHERE `+holdsProject+`
		GROUP BY t.project, p.max_parallel
		HAVING COUNT(*) > COALESCE(p.max_parallel, 1)
		ORDER BY t.project LIMIT 1`).Scan(&project, &limit, &reservations)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: projects.%s.max_parallel %d is below %d reservations", storage.ErrConflict, project, limit, reservations)
}

// Active returns the currently active configuration revision.
func (s *Store) Active(ctx context.Context) (tasks.Revision, error) {
	return scanRevision(s.readDB.QueryRowContext(ctx, `SELECT revisions.id, revisions.data
		FROM hub_state JOIN revisions ON revisions.id = hub_state.active_revision_id`))
}

// Revision returns a stored immutable configuration revision by ID.
func (s *Store) Revision(ctx context.Context, id string) (tasks.Revision, error) {
	return scanRevision(s.readDB.QueryRowContext(ctx, "SELECT id, data FROM revisions WHERE id = ?", id))
}

func scanRevision(row *sql.Row) (tasks.Revision, error) {
	var revision tasks.Revision
	var data string
	err := row.Scan(&revision.ID, &data)
	revision.Data = []byte(data)
	return revision, findError(err)
}
