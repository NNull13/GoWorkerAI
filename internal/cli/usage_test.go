package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestLimitsCommand(t *testing.T) {
	t.Parallel()
	c, requests := startRecordingDaemon(t, map[string]canned{"GET /limits": {
		body: `{"providers":[{"id":"codex","state":"ok","plan":"plus","windows":[{"group":"","minutes":300,"used_percent":23.1,"resets_at":"2026-12-27T00:00:00Z"}]},{"id":"claude","state":"signed_out","windows":[]}]}`,
	}})
	var out strings.Builder
	if err := limitsReport(t.Context(), c, []string{"--refresh"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := requests(); len(got) != 1 || got[0].URI != "/limits?refresh=1" {
		t.Fatalf("requests = %+v", got)
	}
	for _, want := range []string{"PROVIDER", "plus", "300", "23.1%", "2026-12-27T00:00:00Z", "signed_out"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
	out.Reset()
	if err := limitsReport(t.Context(), c, []string{"--json"}, &out); err != nil || !strings.Contains(out.String(), `"used_percent":23.1`) {
		t.Fatalf("JSON report = %q, %v", out.String(), err)
	}
	if err := limitsReport(t.Context(), c, []string{"unexpected"}, &out); err == nil || len(requests()) != 2 {
		t.Fatalf("invalid arguments reached daemon: %v", err)
	}
}

type modelCatalogFunc func(context.Context, string, bool) (client.ModelsReport, error)

func (f modelCatalogFunc) Models(ctx context.Context, id string, refresh bool) (client.ModelsReport, error) {
	return f(ctx, id, refresh)
}

func TestModelsCommand(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		args    []string
		id      string
		refresh bool
		want    string
	}{
		{"JSON for one provider", []string{"codex", "--refresh", "--json"}, "codex", true, `"id":"sample","name":"Sample"`},
		{"table for all providers", nil, "", false, "sample Sample"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			read := func(_ context.Context, id string, refresh bool) (client.ModelsReport, error) {
				if id != tt.id || refresh != tt.refresh {
					t.Fatalf("read %q refresh=%v, want %q refresh=%v", id, refresh, tt.id, tt.refresh)
				}
				return client.ModelsReport{Providers: []client.ProviderModels{
					{ID: "codex", State: "ok", Models: []client.AvailableModel{{ID: "sample", Name: "Sample"}}},
				}}, nil
			}
			var out strings.Builder
			if err := modelsReport(t.Context(), modelCatalogFunc(read), tt.args, &out); err != nil || !strings.Contains(strings.Join(strings.Fields(out.String()), " "), tt.want) {
				t.Fatalf("models report = %s, %v", &out, err)
			}
		})
	}
}
