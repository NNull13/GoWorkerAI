package codex

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

func TestModels(t *testing.T) {
	t.Parallel()
	const sample = `{"models":[{"slug":"example","display_name":"Example","visibility":"list","description":"Example model","supported_reasoning_levels":[{"effort":"low","description":"Quick"}],"default_reasoning_level":"low","account":"private"},{"slug":"internal","display_name":"Internal","visibility":"hide"}]}`
	for _, tt := range []struct {
		name, script string
		wantErr      error
	}{
		{"catalog", `printf '%s\n' '` + sample + `'`, nil},
		{"broken", `printf '%s\n' '{"models":[{}]}'`, agents.ErrModelOutput},
		{"empty", `printf '%s\n' '{"models":[]}'`, agents.ErrNoModels},
		{"oversized", `head -c 3145728 /dev/zero`, agents.ErrModelTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			executable := filepath.Join(t.TempDir(), "codex")
			clitest.Write(t, executable, `[ "$*" = 'debug models' ] || exit 1`+"\n"+tt.script)
			got, err := Models(t.Context(), executable)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("models error = %v, want %v", err, tt.wantErr)
			}
			if err == nil && (len(got) != 1 || got[0].ID != "example" || got[0].Name != "Example" ||
				got[0].Description != "Example model" || got[0].DefaultReasoningLevel != "low" ||
				len(got[0].ReasoningLevels) != 1 || got[0].ReasoningLevels[0].Effort != "low") {
				t.Fatalf("models = %+v", got)
			}
		})
	}
}
