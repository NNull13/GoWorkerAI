package hubtest

import (
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

func ParallelRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	RecoveryGit(t, root, "init", "-q")
	RecoveryGit(t, root, "config", "user.name", "Parallel Test")
	RecoveryGit(t, root, "config", "user.email", "parallel@example.test")
	RecoveryGit(t, root, "commit", "--allow-empty", "-qm", "initial")
	return root
}

func ReceiveParallel[T any](t *testing.T, ch <-chan T) (value T) {
	t.Helper()
	select {
	case value = <-ch:
	case <-time.After(Wait):
		t.Fatal("timed out waiting for worker")
	}
	return value
}

const TwoProjectConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"},"other":{"root":"/other"}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{
		"gated":{"projects":["repo","other"],"steps":[
			{"id":"implement","type":"agent","profile":"agent"},
			{"id":"review","type":"approval","of":["implement"]}
		]},
		"plain":{"projects":["repo","other"],"steps":[
			{"id":"implement","type":"agent","profile":"agent"}
		]}
	},
	"approvals":{"timeout":"1h"}
}`

// SentChildren returns the tasks that a parent started: want of them, or any number if want is negative.
func SentChildren(t *testing.T, db storage.Reader, id string, want int) []string {
	t.Helper()
	children, err := db.Children(t.Context(), id)
	if err != nil || want >= 0 && len(children) != want {
		t.Fatalf("children of %s = %v, %v, want %d", id, children, err, want)
	}
	return children
}
