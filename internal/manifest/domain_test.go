package manifest

import (
	"crypto/sha256"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

func TestCatalogMapsConfig(t *testing.T) {
	c := validConfig()
	c.Executables = map[string]string{adapterCodex: "/usr/local/bin/codex"}
	c = c.normalized()

	cat, err := c.Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if cat.ApprovalTimeout != DefaultApprovalTimeout {
		t.Errorf("ApprovalTimeout = %s", cat.ApprovalTimeout)
	}

	if cat.MaxSlots != 1 || cat.Projects["backend"].MaxParallel != 1 {
		t.Errorf("dispatch defaults: slots=%d project=%d", cat.MaxSlots, cat.Projects["backend"].MaxParallel)
	}
	backend := cat.Projects["backend"]
	if backend.ID != "backend" || backend.Root != c.Projects["backend"].Root {
		t.Errorf("project = %+v", backend)
	}
	if len(backend.Check.Argv) == 0 || backend.Check.Timeout <= 0 {
		t.Errorf("check = %+v", backend.Check)
	}

	dev := cat.Profiles["dev"]
	want := workflows.Profile{
		ID: "dev", Adapter: adapterCodex, Instructions: "Fix the bug.",
		Timeout: DefaultProfileTimeout, Isolation: IsolationNone, Access: AccessReadOnly,
		Executable: "/usr/local/bin/codex",
	}
	if !reflect.DeepEqual(dev, want) {
		t.Errorf("profile = %+v, want %+v", dev, want)
	}
	if got := cat.Profiles["fake"]; got.Executable != "" || got.Access != AccessReadOnly {
		t.Errorf("fake profile = %+v", got)
	}

	fix := cat.Workflows["fix"]
	if fix.ID != "fix" || !fix.AllowsProject("backend") {
		t.Errorf("workflow = %+v", fix)
	}
	names := make([]string, len(fix.Inputs))
	for i, in := range fix.Inputs {
		names[i] = in.Name
	}
	if !reflect.DeepEqual(names, []string{"dry_run", "issue", "mode", "priority"}) {
		t.Errorf("inputs not sorted by name: %v", names)
	}
	if in := fix.Inputs[1]; in.Type != workflows.InputString || !in.Required || in.MaxBytes != 32 {
		t.Errorf("issue input = %+v", in)
	}
	if len(fix.Steps) != 4 {
		t.Fatalf("steps = %d", len(fix.Steps))
	}
	if s := fix.Steps[2]; s.Kind != workflows.StepAgent || s.Profile != "fake" || !reflect.DeepEqual(s.From, []string{"implement", "test"}) {
		t.Errorf("step 2 = %+v", s)
	}
	if s, i, ok := fix.Step("review"); !ok || i != 3 || s.Kind != workflows.StepApproval || len(s.Of) != 2 {
		t.Errorf("review step = %+v, %d, %v", s, i, ok)
	}
	if fix.Steps[1].Kind != workflows.StepCheck {
		t.Errorf("step 1 kind = %q", fix.Steps[1].Kind)
	}
}

func TestCatalogAppliesDefaultsAndDoesNotAlias(t *testing.T) {
	c := validConfig() // not normalized: timeouts empty
	cat, err := c.Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if cat.Profiles["dev"].Timeout != DefaultProfileTimeout || cat.Projects["backend"].Check.Timeout != DefaultCheckTimeout {
		t.Errorf("defaults not applied: %+v %+v", cat.Profiles["dev"], cat.Projects["backend"])
	}
	cat.Workflows["fix"].Projects[0] = "changed"
	cat.Projects["backend"].Check.Argv[0] = "changed"
	if c.Workflows["fix"].Projects[0] != "backend" || c.Projects["backend"].Check.Argv[0] == "changed" {
		t.Error("Catalog aliases the config")
	}
}

func TestCatalogRejectsMalformedDurations(t *testing.T) {
	tests := map[string]func(*configDTO){
		"approvals": func(c *configDTO) { c.Approvals.Timeout = "soon" },
		"profile":   func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Timeout = "soon" }) },
		"check": func(c *configDTO) {
			p := c.Projects["backend"]
			p.Check.Timeout = "soon"
			c.Projects["backend"] = p
		},
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			c := validConfig()
			edit(&c)
			if _, err := c.Catalog(); err == nil {
				t.Error("Catalog accepted a malformed duration")
			}
		})
	}
}

func TestEquivalentYAMLAndJSONShareDigest(t *testing.T) {
	dir := t.TempDir()
	y := mustLoad(t, writeFile(t, dir, "goworker.yaml", specYAML))
	j := mustLoad(t, writeFile(t, dir, "goworker.json", specJSON))
	if a, b := sha256.Sum256(mustCanonical(t, y)), sha256.Sum256(mustCanonical(t, j)); a != b {
		t.Errorf("digests differ: %x vs %x", a, b)
	}
	cy, err := y.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	cj, err := j.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cy, cj) {
		t.Error("catalogs differ for equivalent manifests")
	}
}

func TestAdaptersComeFromTheCaller(t *testing.T) {
	c := validConfig()
	limited := Adapters{{Name: adapterFake}}

	err := c.Validate(limited)
	requireCode(t, err, CodeUnknownAdapter)
	errs, _ := err.(Errors)
	if len(errs) != 1 || errs[0].Path != "profiles.dev.adapter" {
		t.Errorf("errors = %v", err)
	}

	c = validConfig()
	delete(c.Profiles, "dev")
	c.Workflows["fix"] = Workflow{Projects: []string{"backend"}, Steps: []Step{{ID: "a", Type: StepAgent, Profile: "fake"}}}
	if err := c.Validate(limited); err != nil {
		t.Errorf("Validate(limited): %v", err)
	}
	requireCode(t, c.Validate(nil), CodeUnknownAdapter)

	data := mustCanonical(t, c)
	if _, err := Parse(data, limited); err != nil {
		t.Errorf("Parse(limited): %v", err)
	}
	_, err = Parse(data, nil)
	requireCode(t, err, CodeUnknownAdapter)
}

func TestAdapterCapabilities(t *testing.T) {
	c := validConfig()
	c.Executables = map[string]string{"command": "/bin/true"}
	requireCode(t, c.Validate(testAdapters), CodeUnknownAdapter)

	c = validConfig()
	editProfile(&c, "fake", func(p *Profile) { p.Adapter = "command"; p.Access = AccessEditAndRun })
	requireCode(t, c.Validate(testAdapters), CodeUnsupported)

	c = validConfig()
	editProfile(&c, "dev", func(p *Profile) { p.Access = "bogus" })
	requireCode(t, c.Validate(testAdapters), CodeInvalidValue)
}

func TestAdapterErrorMessages(t *testing.T) {
	for _, tt := range []struct {
		name     string
		adapters Adapters
		edit     func(*configDTO)
		path     string
		code     string
		want     string
	}{
		{"native shell", testAdapters, func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Native.Shell = "workspace" }) },
			"profiles.dev.native.shell", CodeUnsupported, "native.shell was replaced by access"},
		{"codex edit", testAdapters, func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Access = AccessEdit }) },
			"profiles.dev.access", CodeUnsupported, `adapter "codex" cannot enforce access "edit"; it supports: read_only with network false; edit_and_run with network false; edit_and_run with network true`},
		{"codex read-only network", testAdapters, func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Network = true }) },
			"profiles.dev.network", CodeUnsupported, `adapter "codex" cannot enforce access "read_only" with network true`},
		{"command edit_and_run", testAdapters, func(c *configDTO) {
			editProfile(c, "fake", func(p *Profile) { p.Adapter = "command"; p.Access = AccessEditAndRun })
		}, "profiles.fake.access", CodeUnsupported, `adapter "command" cannot enforce access "edit_and_run"; it supports: read_only with network false`},
		{"unknown access", testAdapters, func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Access = "full" }) },
			"profiles.dev.access", CodeInvalidValue, `unknown access "full"`},
		{"unknown adapter", Adapters{{Name: adapterFake}}, func(*configDTO) {},
			"profiles.dev.adapter", CodeUnknownAdapter, `want one of "fake"`},
		{"no adapters", nil, func(*configDTO) {}, "profiles.dev.adapter", CodeUnknownAdapter, "no adapters are configured"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			tt.edit(&c)
			var errs Errors
			if !errors.As(c.Validate(tt.adapters), &errs) {
				t.Fatal("want config.Errors")
			}
			for _, e := range errs {
				if e.Code == tt.code && e.Path == tt.path {
					if !strings.Contains(e.Message, tt.want) || strings.HasSuffix(e.Message, ": ") || strings.HasSuffix(e.Message, ", ") {
						t.Fatalf("message = %q, want substring %q", e.Message, tt.want)
					}
					return
				}
			}
			t.Fatalf("no %s at %s in %v", tt.code, tt.path, errs)
		})
	}
}

func TestCatalogCarriesAccessAndNetwork(t *testing.T) {
	c := validConfig().normalized()
	editProfile(&c, "dev", func(p *Profile) { p.Access, p.Network = AccessEditAndRun, true })
	editProfile(&c, "fake", func(p *Profile) { p.Access, p.Network = AccessEdit, true })
	if err := c.Validate(testAdapters); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	cat, err := c.Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if p := cat.Profiles["dev"]; p.Access != AccessEditAndRun || !p.Network {
		t.Errorf("dev = %+v", p)
	}
	if p := cat.Profiles["fake"]; p.Access != AccessEdit || !p.Network {
		t.Errorf("fake = %+v, want the unrestricted adapter to accept every pair", p)
	}
}

func TestCatalogMapsExplicitDispatchLimits(t *testing.T) {
	c := validConfig()
	c.MaxSlots = new(4)
	p := c.Projects["backend"]
	p.MaxParallel = new(2)
	c.Projects["backend"] = p
	cat, err := Parse(mustCanonical(t, c), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if cat.MaxSlots != 4 || cat.Projects["backend"].MaxParallel != 2 {
		t.Fatalf("dispatch limits: slots=%d project=%d", cat.MaxSlots, cat.Projects["backend"].MaxParallel)
	}
}
