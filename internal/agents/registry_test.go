package agents

import (
	"errors"
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func testRegistry() *Registry {
	build := func(Options) (Agent, error) { return nil, nil }
	return NewRegistry(
		Entry{Spec: Spec{Name: "zeta", Manifest: true, Policies: []workflows.Policy{{Access: "a"}, {Access: "b"}}}, New: build},
		Entry{Spec: Spec{Name: "internal"}, New: build},
		Entry{Spec: Spec{Name: "alpha", Manifest: true}, New: func(Options) (Agent, error) { return nil, errors.New("boom") }},
	)
}

func TestRegistryNamesAreSorted(t *testing.T) {
	if got := testRegistry().Names(); !slices.Equal(got, []string{"alpha", "internal", "zeta"}) {
		t.Fatalf("names = %v", got)
	}
}

func TestRegistrySpecsListManifestAgentsOnly(t *testing.T) {
	r := testRegistry()
	var names []string
	for _, s := range r.Specs() {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"zeta", "alpha"}) {
		t.Fatalf("specs = %v, want registry order without internal agents", names)
	}
	r.Specs()[0].Policies[0].Access = "mutated"
	if r.Specs()[0].Policies[0].Access != "a" {
		t.Fatal("Specs shares its policy slices with the registry")
	}
}

func TestRegistryNewAndLookup(t *testing.T) {
	r := testRegistry()
	if _, err := r.New("missing", Options{}); err == nil {
		t.Error("New accepted an unknown name")
	}
	if _, err := r.New("alpha", Options{}); err == nil || err.Error() != "boom" {
		t.Errorf("New did not return the constructor error: %v", err)
	}
	if _, err := r.New("zeta", Options{}); err != nil {
		t.Errorf("New(zeta) = %v", err)
	}
	if _, ok := r.Lookup("missing"); ok {
		t.Error("Lookup found an unknown name")
	}
	if e, ok := r.Lookup("zeta"); !ok || e.Spec.Name != "zeta" {
		t.Errorf("Lookup(zeta) = %+v, %v", e, ok)
	}
}

func TestValidSessionID(t *testing.T) {
	for _, tc := range []struct {
		id    string
		valid bool
	}{
		{"00000000-0000-4000-8000-000000000001", true},
		{"--last", false}, {"00000000-0000-4000-8000-00000000000z", false}, {"", false},
	} {
		if got := ValidSessionID(tc.id); got != tc.valid {
			t.Errorf("ValidSessionID(%q) = %t", tc.id, got)
		}
	}
}
