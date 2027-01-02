package antigravity

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

func TestModels(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, script string
		wantErr      error
	}{
		{"catalog", `printf 'sample-one\tSample One\r\nsample-two\tSample Two\n'`, nil},
		{"broken", `printf 'sample-one\tSample One\nprivate error\n'`, agents.ErrModelOutput},
		{"empty", `printf '\n'`, agents.ErrNoModels},
		{"oversized", `head -c 3145728 /dev/zero`, agents.ErrModelTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			executable := filepath.Join(t.TempDir(), "agy")
			clitest.Write(t, executable, `[ "$*" = models ] || exit 1`+"\n"+tt.script)
			got, err := Models(t.Context(), executable)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("models error = %v, want %v", err, tt.wantErr)
			}
			if err == nil && (len(got) != 2 || got[0].ID != "sample-one" || got[1].Name != "Sample Two") {
				t.Fatalf("models = %+v", got)
			}
		})
	}
}
