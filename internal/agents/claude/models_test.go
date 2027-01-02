package claude

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

func TestModels(t *testing.T) {
	t.Parallel()
	const initReply = `{"type":"control_response","response":{"request_id":"goworker-models","subtype":"success","response":`
	const preamble = `
[ "$*" = '-p --input-format stream-json --output-format stream-json --verbose --restricted --strict-mcp-config --no-session-persistence' ] || exit 1
IFS= read -r request || exit 2
[ "$request" = '{"type":"control_request","request_id":"goworker-models","request":{"subtype":"initialize"}}' ] || exit 3
`
	for _, tt := range []struct {
		name, script string
		wantErr      error
	}{
		{"catalog", `printf '%s\n' '{"type":"control_response","response":{"request_id":"other"}}' '` + initReply +
			`{"account":{"email":"private"},"models":[{"value":"example","displayName":"Example","description":"Example model","supportedEffortLevels":["low","max"]}]}}}'
if IFS= read -r extra; then exit 4; fi`, nil},
		{"broken", `printf '%s\n' '` + initReply + `{"models":[{}]}}}'`, agents.ErrModelOutput},
		{"empty", `printf '%s\n' '` + initReply + `{"models":[]}}}'`, agents.ErrNoModels},
		{"oversized", `head -c 3145728 /dev/zero`, agents.ErrModelTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			executable := filepath.Join(t.TempDir(), "claude")
			clitest.Write(t, executable, preamble+tt.script)
			got, err := Models(t.Context(), executable)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("models error = %v, want %v", err, tt.wantErr)
			}
			if err == nil && (len(got) != 1 || got[0].ID != "example" || got[0].Name != "Example" || got[0].Description != "Example model" ||
				!slices.Equal(got[0].ReasoningLevels, []agents.ReasoningLevel{{Effort: "low"}, {Effort: "max"}})) {
				t.Fatalf("models = %+v", got)
			}
		})
	}
}
