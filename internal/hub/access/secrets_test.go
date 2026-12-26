package access_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/access"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestSecrets(t *testing.T) {
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), StateDir: t.TempDir()})
	if names, err := h.SecretNames(); err != nil || len(names) != 0 {
		t.Fatalf("names = %v, %v", names, err)
	}
	for _, name := range []string{"mail", "old"} {
		if err := h.SetSecret(t.Context(), name, " hunter2\n"); err != nil {
			t.Fatal(err)
		}
	}
	if value, err := h.Secret("mail"); err != nil || value != "hunter2" {
		t.Errorf("secret = %q, %v", value, err)
	}
	info, err := os.Stat(filepath.Join(h.Deliverer.Files.Secrets(), "mail"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file = %v, %v", info, err)
	}
	for _, name := range []string{"../hub", "..", "", "UP", ".hidden"} {
		var known *fault.Error
		if err := h.SetSecret(t.Context(), name, "x"); !errors.As(err, &known) {
			t.Errorf("name %q: %v", name, err)
		}
		if _, err := h.Secret(name); err == nil {
			t.Errorf("name %q was read", name)
		}
	}
	for _, value := range []string{"", "  ", "two\nlines", strings.Repeat("x", access.MaxSecret+1)} {
		if err := h.SetSecret(t.Context(), "mail", value); err == nil || value != "" && strings.Contains(err.Error(), value+"x") {
			t.Errorf("value of %d bytes: %v", len(value), err)
		}
	}
	h.PruneSecrets(workflows.Catalog{Tools: []workflows.Tool{{Name: "mail", Kind: "mail", Credential: "secret:mail"}}})
	if names, err := h.SecretNames(); err != nil || !slices.Equal(names, []string{"mail"}) {
		t.Errorf("names = %v, %v, want only the one in use", names, err)
	}
}

func TestTryTool(t *testing.T) {
	var credential string
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), StateDir: t.TempDir(), ProbeTool: func(_ context.Context, def workflows.Tool, secrets process.Secrets) ([]tools.Info, error) {
		var err error
		credential, err = process.ResolveRef(def.Credential, secrets)
		return []tools.Info{{Name: "read", ReadOnly: true}}, err
	}})
	if err := h.SetSecret(t.Context(), "docs", "kept"); err != nil {
		t.Fatal(err)
	}
	definition := json.RawMessage(`{"kind":"mcp","url":"https://mcp.example.com","credential":"secret:docs"}`)
	for _, tt := range []struct {
		secrets map[string]string
		want    string
	}{{nil, "kept"}, {map[string]string{"docs": "typed"}, "typed"}} {
		trial, err := h.TryTool(t.Context(), definition, tt.secrets)
		if err != nil || len(trial.Tools) != 1 || credential != tt.want {
			t.Errorf("trial = %+v, %v with %q, want %q", trial, err, credential, tt.want)
		}
	}
	if value, err := h.Secret("docs"); err != nil || value != "kept" {
		t.Errorf("the trial kept %q, %v", value, err)
	}
	var known *fault.Error
	if _, err := h.TryTool(t.Context(), json.RawMessage(`{"kind":"mcp","command":"goworker-no-such-program"}`), nil); !errors.As(err, &known) || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("missing program: %v", err)
	}
}
