package client

import (
	"encoding/json"
	"testing"
)

func TestSuperseded(t *testing.T) {
	t.Parallel()
	task := func(id string, seq int64, status TaskStatus, parent, inputs string) Task {
		return Task{ID: id, Seq: seq, Status: status, Workflow: "w", Project: "p", ParentID: parent, Inputs: json.RawMessage(inputs)}
	}
	based := task("t3", 3, TaskQueued, "", `{}`)
	based.BaseTask = "t0"
	tests := []struct {
		name string
		list []Task
		want []string
	}{
		{"resubmitted failure", []Task{task("t1", 1, TaskFailed, "", `{"a":1}`), task("t2", 2, TaskQueued, "", `{ "a": 1 }`)}, []string{"t1"}},
		{"different inputs", []Task{task("t1", 1, TaskFailed, "", `{"a":1}`), task("t2", 2, TaskSucceeded, "", `{"a":2}`)}, nil},
		{"older task is not a replacement", []Task{task("t1", 2, TaskFailed, "", `{}`), task("t2", 1, TaskSucceeded, "", `{}`)}, nil},
		{"different parent", []Task{task("t1", 1, TaskInterrupted, "t0", `{}`), task("t2", 2, TaskRunning, "", `{}`)}, nil},
		{"same parent", []Task{task("t1", 1, TaskInterrupted, "t0", `{}`), task("t2", 2, TaskRunning, "t0", `{}`)}, []string{"t1"}},
		{"different base", []Task{task("t1", 1, TaskFailed, "", `{}`), based}, nil},
		{"only failures are replaced", []Task{task("t1", 1, TaskSucceeded, "", `{}`), task("t2", 2, TaskSucceeded, "", `{}`)}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Superseded(tt.list)
			if len(got) != len(tt.want) {
				t.Fatalf("Superseded() = %v, want %v", got, tt.want)
			}
			for _, id := range tt.want {
				if !got[id] {
					t.Errorf("Superseded() = %v, missing %s", got, id)
				}
			}
		})
	}
}
