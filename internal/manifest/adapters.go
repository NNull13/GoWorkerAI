package manifest

import (
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Adapter describes an agent adapter the caller can run. The package knows
// no adapter by name: callers pass the adapters they support to Load, Parse,
// Validate and Canonical.
type Adapter struct {
	MaxTurns bool
	// StepContinuation reports support for resuming an unfinished step.
	StepContinuation bool
	// ValidModel optionally validates explicit model names in a model list.
	ValidModel func(string) bool
	// Name is the value profiles use in their adapter field.
	Name string

	// Policies lists the access and network combinations the adapter can
	// enforce. An empty list accepts every combination.
	Policies []workflows.Policy

	// AcceptsExecutable reports whether the manifest may bind an executable
	// path to the adapter in its executables map.
	AcceptsExecutable bool
}

// Adapters is the set of adapters a manifest may reference.
type Adapters []Adapter

// lookup returns the adapter with the given name.
func (a Adapters) lookup(name string) (Adapter, bool) {
	i := slices.IndexFunc(a, func(x Adapter) bool { return x.Name == name })
	if i < 0 {
		return Adapter{}, false
	}
	return a[i], true
}

// names returns the adapter names as a quoted, comma separated list.
func (a Adapters) names() string {
	quoted := make([]string, len(a))
	for i, x := range a {
		quoted[i] = `"` + x.Name + `"`
	}
	return strings.Join(quoted, ", ")
}

// allows reports whether the adapter can enforce the access and network pair.
func (a Adapter) allows(p workflows.Policy) bool {
	return len(a.Policies) == 0 || slices.Contains(a.Policies, p)
}

// allowsAccess reports whether any supported pair uses the access level.
func (a Adapter) allowsAccess(access string) bool {
	return len(a.Policies) == 0 || slices.ContainsFunc(a.Policies, func(p workflows.Policy) bool { return p.Access == access })
}

// policyList describes the supported pairs, such as `access "edit" with
// network false`. An adapter without a restriction supports every pair.
func (a Adapter) policyList() string {
	if len(a.Policies) == 0 {
		return "every combination"
	}
	parts := make([]string, len(a.Policies))
	for i, p := range a.Policies {
		parts[i] = fmt.Sprintf("%s with network %t", p.Access, p.Network)
	}
	return strings.Join(parts, "; ")
}
