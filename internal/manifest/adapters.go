package manifest

import (
	"slices"
	"strings"
)

// Adapter describes an agent adapter the caller can run. The package knows
// no adapter by name: callers pass the adapters they support to Load, Parse,
// Validate and Canonical.
type Adapter struct {
	// Name is the value profiles use in their adapter field.
	Name string

	// DefaultShell is the native shell mode applied when a profile omits
	// native.shell. Leave it empty when the adapter has no default.
	DefaultShell string

	// Shells lists the native shell modes the adapter can honor. An empty
	// list accepts every mode.
	Shells []string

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

// allows reports whether the adapter can honor the shell mode.
func (x Adapter) allows(shell string) bool {
	return len(x.Shells) == 0 || slices.Contains(x.Shells, shell)
}

// shellList returns the shell modes the adapter accepts as a quoted list
// joined with "or". An adapter without a restriction accepts every mode.
func (x Adapter) shellList() string {
	modes := x.Shells
	if len(modes) == 0 {
		modes = []string{ShellNone, ShellReadOnly, ShellWorkspace}
	}
	quoted := make([]string, len(modes))
	for i, m := range modes {
		quoted[i] = `"` + m + `"`
	}
	if len(quoted) == 1 {
		return quoted[0]
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
}
