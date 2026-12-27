package models

import (
	"cmp"
	"slices"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// adapterTurns shares the task steps of each profile among its adapters, one
// for each in turn. Tokens of two providers do not compare, and a step reports
// its own only at the end, so steps that start together count from the start.
type adapterTurns struct {
	mu sync.Mutex
	// used lists for each profile the one that had its turn longest ago first.
	used map[string][]storage.ProviderModel
}

// next gives the turn to the choice that had it longest ago. The first time, it
// reads from the store what ran before the daemon started.
func (t *adapterTurns) next(profile string, available []workflows.Choice, before func() ([]storage.ProviderModel, error)) (workflows.Choice, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	used, ok := t.used[profile]
	if !ok {
		var err error
		if used, err = before(); err != nil {
			return workflows.Choice{}, err
		}
	}
	turn := func(choice workflows.Choice) storage.ProviderModel {
		return storage.ProviderModel{Provider: choice.Adapter, Model: choice.Model}
	}
	chosen := slices.MinFunc(available, func(a, b workflows.Choice) int {
		return cmp.Compare(slices.Index(used, turn(a)), slices.Index(used, turn(b)))
	})
	if t.used == nil {
		t.used = make(map[string][]storage.ProviderModel)
	}
	used = slices.DeleteFunc(slices.Clone(used), func(old storage.ProviderModel) bool { return old == turn(chosen) })
	t.used[profile] = append(used, turn(chosen))
	return chosen, nil
}
