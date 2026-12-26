package manifest

import (
	"crypto/sha256"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

func TestCatalogMapsConfig(t *testing.T) {
	c := validConfig()
	c.Executables = map[string]string{adapterCodex: "/usr/local/bin/codex"}
	c = c.normalized()

	cat, err := c.Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if got := workflows.EffectiveRails(cat, "backend", "fix").Approval.Timeout; got != DefaultApprovalTimeout {
		t.Errorf("approval timeout = %s", got)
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
	var errs Errors
	if !errors.As(err, &errs) || len(errs) != 1 || errs[0].Path != "profiles.dev.adapter" {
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

func TestLegacyManifestAuthorityDigest(t *testing.T) {
	cat, err := Parse([]byte(specJSON), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	// The approval timeout left this digest when it moved to rails.
	const want = "fbcf9f5930ca063a38e822f71598263c1522c8e48847bb731b4bfe923c847c19"
	if got, ok := authority.Of(cat, "backend", "fix"); !ok || got != want {
		t.Fatalf("authority = %q, %t, want %q", got, ok, want)
	}
}

func TestLoadExpandsImplicitCheckAndRewritesEachApproval(t *testing.T) {
	src := strings.Replace(specYAML,
		"      - {id: implement, type: agent, profile: senior-dev}\n"+
			"      - {id: test, type: check}\n"+
			"      - {id: review, type: approval, of: [implement, test]}",
		"      - {id: implement, type: agent, profile: senior-dev, check: true, max_fix_attempts: 2}\n"+
			"      - {id: review, type: approval, of: [implement], revise: implement}\n"+
			"      - {id: audit, type: agent, profile: senior-dev, from: [implement], check: false}\n"+
			"      - {id: final, type: approval, of: [audit, implement]}", 1)
	path := writeFile(t, t.TempDir(), "goworker.yaml", src)
	cat, err := Load(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	want := []workflows.Step{
		{ID: "implement", Kind: workflows.StepAgent, Profile: "senior-dev", Check: true, MaxFixAttempts: 2},
		{ID: "implement.check", Kind: workflows.StepCheck},
		{ID: "review", Kind: workflows.StepApproval, Of: []string{"implement", "implement.check"}, Revise: "implement"},
		{ID: "audit", Kind: workflows.StepAgent, Profile: "senior-dev", From: []string{"implement"}},
		{ID: "final", Kind: workflows.StepApproval, Of: []string{"audit", "implement", "implement.check"}},
	}
	if steps := cat.Workflows["fix"].Steps; !reflect.DeepEqual(steps, want) {
		t.Fatalf("steps = %+v, want %+v", steps, want)
	}

	data, err := LoadSnapshot(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, canonical, err := ParseSnapshot(data, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(canonical) || !reflect.DeepEqual(reloaded, cat) {
		t.Fatalf("snapshot round trip changed the workflow: %s", canonical)
	}

	explicit := strings.ReplaceAll(src, ", check: true, max_fix_attempts: 2}", ", max_fix_attempts: 2}\n      - {id: implement.check, type: check}")
	explicit = strings.Replace(explicit, "of: [implement]", "of: [implement, implement.check]", 1)
	explicit = strings.Replace(explicit, "of: [audit, implement]", "of: [audit, implement, implement.check]", 1)
	explicitCatalog, err := Load(writeFile(t, t.TempDir(), "goworker.yaml", explicit), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	implicitHash, _ := authority.Of(cat, "backend", "fix")
	if explicitHash, ok := authority.Of(explicitCatalog, "backend", "fix"); !ok || explicitHash != implicitHash {
		t.Fatalf("implicit authority %q differs from explicit authority %q", implicitHash, explicitHash)
	}
}

func TestKeepAwakeCanonicalAndAuthority(t *testing.T) {
	cfg := validConfig()
	defaultSnapshot, err := cfg.Canonical(testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, field string
		want        bool
	}{
		{"omitted defaults on", "", true},
		{"enabled is the default", `"keep_awake":true,`, true},
		{"disabled", `"keep_awake":false,`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := []byte("{" + tt.field + string(defaultSnapshot[1:]))
			cat, snapshot, err := ParseSnapshot(raw, testAdapters)
			if err != nil || cat.KeepAwake != tt.want {
				t.Fatalf("KeepAwake = %t, err = %v, want %t", cat.KeepAwake, err, tt.want)
			}
			if recorded := strings.Contains(string(snapshot), `"keep_awake":false`); recorded == tt.want {
				t.Fatalf("snapshot records opt-out = %t, want %t: %s", recorded, !tt.want, snapshot)
			}
			if tt.want && string(snapshot) != string(defaultSnapshot) {
				t.Fatalf("the default changed the canonical snapshot: %s", snapshot)
			}
			baseline, err := Parse(defaultSnapshot, testAdapters)
			if err != nil {
				t.Fatal(err)
			}
			if changes := authority.Changes(baseline, cat); len(changes) != 0 {
				t.Fatalf("authority changes = %v", changes)
			}
		})
	}
}

func TestKeepAwakeYAML(t *testing.T) {
	cfg, err := decode([]byte("apiVersion: goworker/v1\nkeep_awake: false\n"), formatYAML)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := cfg.Catalog()
	if err != nil || cat.KeepAwake {
		t.Fatalf("KeepAwake = %t, err = %v", cat.KeepAwake, err)
	}
}

func TestCatalogMapsCheckLint(t *testing.T) {
	tests := []struct {
		name string
		lint *Command
		want workflows.Command
	}{
		{"none", nil, workflows.Command{}},
		{"explicit", &Command{Argv: []string{"golangci-lint", "run"}, Timeout: "5m"}, workflows.Command{Argv: []string{"golangci-lint", "run"}, Timeout: 5 * time.Minute}},
		{"default timeout", &Command{Argv: []string{"golangci-lint", "run"}}, workflows.Command{Argv: []string{"golangci-lint", "run"}, Timeout: 10 * time.Minute}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			p := c.Projects["backend"]
			p.Check.Lint = tt.lint
			c.Projects["backend"] = p
			cat, err := c.Catalog()
			if err != nil {
				t.Fatal(err)
			}
			if got := cat.Projects["backend"].Lint; !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Lint = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCatalogMapsCheckMaxParallel(t *testing.T) {
	number := func(n int) *int { return &n }
	tests := []struct {
		name  string
		limit *int
		want  int
	}{
		{"omitted", nil, 0},
		{"two", number(2), 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			p := c.Projects["backend"]
			p.MaxParallel = number(2)
			p.Check.MaxParallel = tt.limit
			c.Projects["backend"] = p
			cat, err := c.Catalog()
			if err != nil {
				t.Fatal(err)
			}
			if got := cat.Projects["backend"].Check.MaxParallel; got != tt.want {
				t.Fatalf("Check.MaxParallel = %d, want %d", got, tt.want)
			}
		})
	}
}
