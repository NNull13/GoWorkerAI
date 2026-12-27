package hub

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest/compare"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Preview says what a publication would change.
type Preview struct {
	// Active is the revision that it was compared with, or none.
	Active string
	// Changes has those of permissions first.
	Changes []PreviewChange
	// Authority lists what needs a confirmation, as Apply reports it.
	Authority []string
	// Stops lists the unfinished tasks that would wait for a repin.
	Stops []string
}

// PreviewChange is a difference with the active configuration.
type PreviewChange struct {
	compare.Change
	// Permission says that it changes what may run, what may start work, or what
	// a rule lets through.
	Permission bool
}

// Preview compares a configuration with the active one. It publishes nothing
// and runs no code, so a publication can still find a problem in a new tool.
func (h *Hub) Preview(ctx context.Context, data []byte) (Preview, error) {
	next, data, err := h.readConfig(data)
	if err != nil {
		return Preview{}, err
	}
	preview := Preview{Active: "none"}
	var prior workflows.Catalog
	var before []byte
	active, err := h.db.Active(ctx)
	first := errors.Is(err, storage.ErrNotFound)
	switch {
	case first:
	case err != nil:
		return Preview{}, err
	default:
		preview.Active = active.ID
		if prior, err = h.Catalog(active); err != nil {
			return Preview{}, err
		}
		// An older version may have stored it without a default of this one.
		if before, err = manifest.Normalize(active.Data, h.specs); err != nil {
			return Preview{}, err
		}
	}
	changes, err := compare.Changes(before, data, risk.HoldsSecret)
	if err != nil {
		return Preview{}, err
	}
	changed := toConfirm(prior, next, false)
	for _, change := range changes {
		preview.Changes = append(preview.Changes, PreviewChange{Change: change, Permission: changesPermission(change, changed)})
	}
	slices.SortStableFunc(preview.Changes, func(a, b PreviewChange) int {
		switch {
		case a.Permission == b.Permission:
			return 0
		case a.Permission:
			return -1
		}
		return 1
	})
	preview.Authority = toConfirm(prior, next, first)
	preview.Stops, err = h.StoppedTasks(ctx, next)
	return preview, err
}

// harmless lists the fields of each thing that grant nothing, as package
// authority leaves them out. A field that is not here counts as a permission.
var harmless = map[string][]string{
	compare.Profile:  {"model", "models", "model_strategy", "adapter_strategy", "instructions", "timeout"},
	compare.Member:   {"description", "max_parallel"},
	compare.Workflow: {"inputs", "fresh_session"},
	compare.Step:     {"prompt", "context", "fresh_session"},
	compare.Trigger:  {"sample"},
	compare.Tool:     {"description", "examples"},
}

// changesPermission reports whether a change is one of permissions, from the
// changed authority of the whole configuration.
func changesPermission(change compare.Change, changed []string) bool {
	field, _, _ := strings.Cut(change.Field, ".")
	if slices.Contains(harmless[change.Thing], field) {
		return false
	}
	has := func(prefix string) bool {
		return slices.ContainsFunc(changed, func(code string) bool { return strings.HasPrefix(code, prefix) })
	}
	switch change.Thing {
	case compare.Tool, compare.Member, compare.Skill:
		// What they grant shows up as a change of the workflows that use them.
		return true
	case compare.Project:
		if field == "max_parallel" {
			return slices.Contains(changed, "dispatch/project/"+change.Name)
		}
		return slices.Contains(changed, "project/"+change.Name)
	case compare.Profile:
		return slices.Contains(changed, "profile/"+change.Name)
	case compare.Trigger:
		return slices.Contains(changed, "trigger/"+change.Name)
	case compare.Webhooks:
		return has("webhooks/")
	case compare.Workflow:
		return has("workflow/" + change.Name + "/")
	case compare.Step:
		if field == "policy" {
			return slices.ContainsFunc(changed, func(code string) bool {
				return strings.HasPrefix(code, "rails/"+change.Workflow+"/") && strings.HasSuffix(code, "/steps."+change.Name+".policy")
			})
		}
		return field != "label" && !strings.HasSuffix(change.Field, ".label") && has("workflow/"+change.Workflow+"/")
	case compare.Rule:
		return loosensRule(change, changed)
	}
	return change.Name == "max_slots" && slices.Contains(changed, "dispatch/max_slots") || strings.HasPrefix(change.Name, "executables")
}

// loosensRule reports whether some workflow is less bound after the change of a rule.
func loosensRule(change compare.Change, changed []string) bool {
	return slices.ContainsFunc(changed, func(code string) bool {
		scope := strings.SplitN(code, "/", 4)
		return len(scope) == 4 && scope[0] == "rails" &&
			(change.Workflow == "" || change.Workflow == scope[1]) && (change.Project == "" || change.Project == scope[2]) &&
			(change.Name == scope[3] || strings.HasPrefix(change.Name, scope[3]+"."))
	})
}
