package hubtest

import (
	"testing"
	"time"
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
