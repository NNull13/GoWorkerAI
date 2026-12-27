package models

import (
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestAdapterTurnsGoAroundAndPassOverWhatIsMissing(t *testing.T) {
	a, b, c := workflows.Choice{Adapter: "codex"}, workflows.Choice{Adapter: "claude"}, workflows.Choice{Adapter: "claude", Model: "opus"}
	all := []workflows.Choice{a, b, c}
	var turns adapterTurns
	// Before the daemon started, codex ran last and claude before it.
	before := func() ([]storage.ProviderModel, error) {
		return []storage.ProviderModel{{Provider: "claude"}, {Provider: "codex"}}, nil
	}
	for i, tt := range []struct {
		available []workflows.Choice
		want      workflows.Choice
	}{
		{all, c}, {all, b}, {all, a}, {all, c}, {[]workflows.Choice{a, c}, a}, {all, b}, {all, c}, {all, a},
	} {
		got, err := turns.next("writer", tt.available, before)
		if err != nil || got != tt.want {
			t.Fatalf("turn %d = %+v, %v, want %+v", i, got, err, tt.want)
		}
	}
	none := func() ([]storage.ProviderModel, error) { return nil, nil }
	if got, err := turns.next("reviewer", all, none); err != nil || got != a {
		t.Fatalf("first turn of another profile = %+v, %v", got, err)
	}
	failed := errors.New("store down")
	if _, err := turns.next("third", all, func() ([]storage.ProviderModel, error) { return nil, failed }); !errors.Is(err, failed) {
		t.Fatalf("error = %v", err)
	}
}
