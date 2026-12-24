package sqlite

import (
	"context"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// ReportTree returns a task and every task below it, parents before children
// and siblings oldest first. One read transaction supplies all of it, so the
// evidence never mixes states that were not committed together.
func (s *Store) ReportTree(ctx context.Context, id string, kinds ...tasks.EventKind) ([]storage.TaskAudit, error) {
	rootNum, err := parseID(taskPrefix, id)
	if err != nil {
		return nil, err
	}
	tx, err := s.readDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var tree []storage.TaskAudit
	seen := map[int64]bool{}
	for stack := []int64{rootNum}; len(stack) > 0; {
		num := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[num] {
			continue
		}
		seen[num] = true
		audit, err := taskAudit(ctx, tx, num, kinds)
		if err != nil {
			return nil, err
		}
		tree = append(tree, audit)
		children, err := queryChildren(ctx, tx, num)
		if err != nil {
			return nil, err
		}
		// Push in reverse so the oldest child is read first.
		for _, c := range slices.Backward(children) {
			child, err := parseID(taskPrefix, c)
			if err != nil {
				return nil, err
			}
			stack = append(stack, child)
		}
	}
	return tree, nil
}

func taskAudit(ctx context.Context, q queryer, taskNum int64, kinds []tasks.EventKind) (storage.TaskAudit, error) {
	var audit storage.TaskAudit
	var err error
	if audit.Task, err = getTask(ctx, q, taskNum); err != nil {
		return audit, err
	}
	if audit.Steps, err = queryTaskSteps(ctx, q, taskNum); err != nil {
		return audit, err
	}
	if audit.Events, err = queryEvents(ctx, q, taskNum, kinds); err != nil {
		return audit, err
	}
	rows, err := q.QueryContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE task_id = ? ORDER BY id", taskNum)
	if err != nil {
		return audit, err
	}
	defer rows.Close()
	for rows.Next() {
		approval, _, _, err := scanApproval(rows)
		if err != nil {
			return audit, fmt.Errorf("read approval of %s: %w", audit.Task.ID, err)
		}
		audit.Approvals = append(audit.Approvals, approval)
	}
	return audit, rows.Err()
}
