package delivery

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestDeliverySubject(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, inputs, want string
	}{
		{"summary", `{"summary":"  Useful change  \nignore","brief":"Other"}`, "Useful change"},
		{"summary with a carriage return", `{"summary":"\r\nUseful change\rignore"}`, "Useful change"},
		{"no board ID", `{"summary":"Useful change","board_id":"TD-006"}`, "Useful change"},
		{"main text", `{"board_id":"TD-006","summary":" ","issue":"\n Crash on start \nmore","brief":7}`, "Crash on start"},
		{"other text input", `{"board_id":"TD-006","zeta":"z","alpha":"a"}`, "a"},
		{"long", `{"summary":"` + strings.Repeat("é", 80) + `"}`, strings.Repeat("é", 72)},
		{"only a board ID", `{"board_id":"TD-006"}`, "demo: task t_0001"},
		{"no text", `{"summary":42,"board_id":true}`, "demo: task t_0001"},
		{"terminal escape", `{"summary":"Fix \u001b[2J\u001b[31mlogin\u0007"}`, "Fix [2J [31mlogin"},
		{"bidi override", `{"summary":"Add \u202Eevil\u202C admin check"}`, "Add evil admin check"},
		{"NUL byte", `{"summary":"Fix\u0000 the form"}`, "Fix the form"},
		{"only control characters", `{"summary":"\u001b\u0007","issue":"Crash on start"}`, "Crash on start"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			task := tasks.Task{ID: "t_0001", Workflow: "demo", Inputs: json.RawMessage(tt.inputs)}
			if got := deliverySubject(task); got != tt.want {
				t.Fatalf("deliverySubject = %q, want %q", got, tt.want)
			}
		})
	}
}
