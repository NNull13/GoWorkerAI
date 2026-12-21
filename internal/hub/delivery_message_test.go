package hub

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestDeliveryMessage(t *testing.T) {
	cases := []struct {
		name    string
		inputs  string
		subject string
	}{
		{"summary", `{"summary":"  Useful change  \nignore"}`, "Useful change"},
		{"prefix", `{"summary":"Useful change","board_id":" TD-006 "}`, "TD-006 · Useful change"},
		{"no duplicate", `{"summary":"TD-006 · Useful change","board_id":"TD-006"}`, "TD-006 · Useful change"},
		{"long", `{"summary":"` + strings.Repeat("é", 80) + `"}`, strings.Repeat("é", 72)},
		{"missing", `{}`, "demo: task t_0001"},
		{"non-string", `{"summary":42,"board_id":true}`, "demo: task t_0001"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := tasks.Task{ID: "t_0001", Workflow: "demo", Inputs: json.RawMessage(tc.inputs)}
			want := tc.subject + "\n\nTask: t_0001\nWorkflow: demo"
			if got := deliveryMessage(task); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}
