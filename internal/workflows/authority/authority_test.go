package authority

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func authorityFixture() workflows.Catalog {
	return workflows.Catalog{
		Projects: map[string]workflows.Project{"repo": {Root: "/repo"}},
		Rails:    workflows.Rails{Approval: workflows.ApprovalRails{Timeout: time.Hour}},
		Profiles: map[string]workflows.Profile{"agent": {Adapter: "fake", Access: workflows.AccessReadOnly}},
		Workflows: map[string]workflows.Workflow{
			"flow": {Projects: []string{"repo"}, Steps: []workflows.Step{
				{ID: "agent", Kind: workflows.StepAgent, Profile: "agent"},
				{ID: "review", Kind: workflows.StepApproval, Of: []string{"agent"}},
			}},
		},
	}
}

func roleAuthorityFixture() workflows.Catalog {
	cat := authorityFixture()
	cat.Profiles["editor"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessEdit}
	cat.Profiles["alternate"] = cat.Profiles["agent"]
	cat.Team = map[string]workflows.TeamMember{
		"grace": {Profile: "editor", Role: "worker"},
		"ada":   {Profile: "agent", Role: "worker"},
		"lin":   {Profile: "agent", Role: "unused"},
	}
	cat.Workflows["flow"].Steps[0] = workflows.Step{ID: "agent", Kind: workflows.StepAgent, Role: "worker"}
	return cat
}

func TestRoleAuthoritySortsMembersByName(t *testing.T) {
	cat := roleAuthorityFixture()
	step := cat.Workflows["flow"].Steps[0]
	const want = `{"role":"worker","cross_provider":false,"members":[` +
		`{"name":"ada","profile":"agent","authority":["fake","",{"access":"read_only","network":false},"",null]},` +
		`{"name":"grace","profile":"editor","authority":["fake","",{"access":"edit","network":false},"",null]}]}`
	for range 20 {
		role, ok := roleAuthority(cat, step, roleMembers(cat, step.Role))
		got, err := json.Marshal(role)
		if !ok || err != nil || string(got) != want {
			t.Fatalf("role authority = %s, %t, %v, want %s", got, ok, err, want)
		}
	}
}

func TestAuthorityChangesOnRoleSteps(t *testing.T) {
	prior := roleAuthorityFixture()
	for _, tt := range []struct {
		name string
		edit func(workflows.Catalog)
		want []string
	}{
		{"add member with shared profile", func(c workflows.Catalog) { c.Team["sam"] = c.Team["ada"] }, []string{"workflow/flow/repo"}},
		{"remove member", func(c workflows.Catalog) { delete(c.Team, "ada") }, []string{"workflow/flow/repo"}},
		{"rename member", func(c workflows.Catalog) {
			c.Team["sam"] = c.Team["ada"]
			delete(c.Team, "ada")
		}, []string{"workflow/flow/repo"}},
		{"move member to unused role", func(c workflows.Catalog) {
			c.Team["ada"] = workflows.TeamMember{Profile: "agent", Role: "unused"}
		}, []string{"workflow/flow/repo"}},
		{"switch to profile with equal permissions", func(c workflows.Catalog) {
			c.Team["ada"] = workflows.TeamMember{Profile: "alternate", Role: "worker"}
		}, []string{"workflow/flow/repo"}},
		{"change member profile permissions", func(c workflows.Catalog) {
			c.Profiles["editor"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessEdit, Network: true}
		}, []string{"profile/editor", "workflow/flow/repo"}},
		{"add an alternate adapter", func(c workflows.Catalog) {
			c.Profiles["editor"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessEdit, Alternates: []workflows.Choice{{Adapter: "codex"}}}
		}, []string{"profile/editor", "workflow/flow/repo"}},
		{"change how the adapters share the work", func(c workflows.Catalog) {
			c.Profiles["editor"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessEdit, AdapterStrategy: workflows.ModelRotate}
		}, nil},
		{"toggle cross provider", func(c workflows.Catalog) { c.Workflows["flow"].Steps[0].CrossProvider = true }, []string{"workflow/flow/repo"}},
		{"change member description", func(c workflows.Catalog) {
			c.Team["ada"] = workflows.TeamMember{Profile: "agent", Role: "worker", Description: "Reviews changes."}
		}, nil},
		{"change member max parallel", func(c workflows.Catalog) {
			c.Team["ada"] = workflows.TeamMember{Profile: "agent", Role: "worker", MaxParallel: 2}
		}, nil},
		{"change unused role member", func(c workflows.Catalog) {
			c.Team["lin"] = workflows.TeamMember{Profile: "editor", Role: "unused"}
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next := roleAuthorityFixture()
			tt.edit(next)
			if got := Changes(prior, next); !slices.Equal(got, tt.want) {
				t.Fatalf("Changes = %v, want %v", got, tt.want)
			}
		})
	}
}

func stepAuthorityFixture() workflows.Catalog {
	cat := roleAuthorityFixture()
	cat.Tools = []workflows.Tool{{Name: "docs", Kind: "mcp", Expose: []string{"search"}}, {Name: "notes", Kind: "hub"}}
	cat.Profiles["editor"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessEdit, Tools: []string{"docs.search"}}
	flow := cat.Workflows["flow"]
	flow.Steps = []workflows.Step{flow.Steps[0], {ID: "verify", Kind: workflows.StepCheck}, {ID: "review", Kind: workflows.StepApproval, Of: []string{"agent"}}}
	cat.Workflows["flow"] = flow
	return cat
}

func TestSameStepAuthority(t *testing.T) {
	prior := stepAuthorityFixture()
	for _, tt := range []struct {
		name string
		step string
		edit func(workflows.Catalog)
		want bool
	}{
		{"unchanged", "agent", func(workflows.Catalog) {}, true},
		{"member joins the role", "agent", func(c workflows.Catalog) { c.Team["sam"] = c.Team["ada"] }, true},
		{"unused role member changes", "agent", func(c workflows.Catalog) { c.Team["lin"] = workflows.TeamMember{Profile: "editor", Role: "unused"} }, true},
		{"new workflow", "agent", func(c workflows.Catalog) { c.Workflows["other"] = c.Workflows["flow"] }, true},
		{"ungranted tool changes", "agent", func(c workflows.Catalog) { c.Tools[1].Effect = true }, true},
		{"check command changes outside a check step", "agent", func(c workflows.Catalog) {
			c.Projects["repo"] = workflows.Project{Root: "/repo", Check: workflows.Command{Argv: []string{"make"}}}
		}, true},
		{"later step changes", "agent", func(c workflows.Catalog) { c.Workflows["flow"].Steps[2].MaxRevisions = 3 }, true},
		{"rework is added", "agent", func(c workflows.Catalog) {
			c.Workflows["flow"].Steps[0].Rework = &workflows.Rework{Step: "agent", Field: "verdict", Equals: "changes", MaxRounds: 2}
		}, false},
		{"member leaves", "agent", func(c workflows.Catalog) { delete(c.Team, "ada") }, false},
		{"member changes role", "agent", func(c workflows.Catalog) { c.Team["ada"] = workflows.TeamMember{Profile: "agent", Role: "unused"} }, false},
		{"member profile widens", "agent", func(c workflows.Catalog) {
			c.Profiles["editor"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessEdit, Network: true, Tools: []string{"docs.search"}}
		}, false},
		{"granted tool changes", "agent", func(c workflows.Catalog) { c.Tools[0].Command = "docs-server" }, false},
		{"project root moves", "review", func(c workflows.Catalog) { c.Projects["repo"] = workflows.Project{Root: "/moved"} }, false},
		{"check command changes", "verify", func(c workflows.Catalog) {
			c.Projects["repo"] = workflows.Project{Root: "/repo", Check: workflows.Command{Argv: []string{"make"}}}
		}, false},
		{"step removed", "review", func(c workflows.Catalog) {
			flow := c.Workflows["flow"]
			flow.Steps = flow.Steps[:2]
			c.Workflows["flow"] = flow
		}, false},
		{"project no longer allowed", "agent", func(c workflows.Catalog) {
			flow := c.Workflows["flow"]
			flow.Projects = []string{"other"}
			c.Workflows["flow"] = flow
		}, false},
		{"unknown step", "missing", func(workflows.Catalog) {}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			next := stepAuthorityFixture()
			tt.edit(next)
			if got := SameStep(prior, next, "repo", "flow", tt.step); got != tt.want {
				t.Fatalf("SameStep(%s) = %t, want %t", tt.step, got, tt.want)
			}
		})
	}
}

func TestAuthorityRequiresRoleMembersAndTheirProfiles(t *testing.T) {
	cat := roleAuthorityFixture()
	delete(cat.Profiles, "editor")
	if hash, ok := Of(cat, "repo", "flow"); ok || hash != "" {
		t.Errorf("Authority with a missing role member profile = %q, %t", hash, ok)
	}
	cat.Workflows["flow"].Steps[0].Role = "missing"
	if hash, ok := Of(cat, "repo", "flow"); ok || hash != "" {
		t.Errorf("Authority with a missing role = %q, %t", hash, ok)
	}
}

func TestAuthorityOfProjectCommands(t *testing.T) {
	prior := authorityFixture()
	project := prior.Projects["repo"]
	project.Check = workflows.Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute}
	prior.Projects["repo"] = project
	// This digest uses the canonical check encoding before Format was added,
	// without the approval timeout, which moved to rails.
	const want = "c25098d89502c6b232fbc5266c79e7b0bb50f0dc54f629fa5a9a527195383337"
	if got, ok := Of(prior, "repo", "flow"); !ok || got != want {
		t.Fatalf("authority with omitted format = %q, %t, want %s", got, ok, want)
	}

	for name, change := range map[string]func(*workflows.Project){
		"check format": func(p *workflows.Project) { p.Check.Format = workflows.CheckFormatGoTest },
		"setup":        func(p *workflows.Project) { p.Setup.Argv = []string{"npm", "ci"} },
		"setup timeout": func(p *workflows.Project) {
			p.Setup = workflows.Command{Argv: []string{"npm", "ci"}, Timeout: time.Hour}
		},
	} {
		next, changed := authorityFixture(), project
		change(&changed)
		next.Projects["repo"] = changed
		if got, want := Changes(prior, next), []string{"project/repo", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: Changes = %v, want %v", name, got, want)
		}
	}
}

func TestAuthorityChanges(t *testing.T) {
	prior, next := authorityFixture(), authorityFixture()
	next.Profiles["agent"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessReadOnly, Instructions: "Revised"}
	next.Workflows["flow"].Steps[0].Prompt = "Revised prompt"
	if got := Changes(prior, next); len(got) != 0 {
		t.Fatalf("instruction and prompt changes changed authority: %v", got)
	}
	next.Profiles["agent"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessEdit}
	next.Projects["repo"] = workflows.Project{Root: "/another-repo"}
	if got, want := Changes(prior, next), []string{"profile/agent", "project/repo", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes = %v, want %v", got, want)
	}
}

func TestAuthorityChangesOnNetwork(t *testing.T) {
	prior, next := authorityFixture(), authorityFixture()
	next.Profiles["agent"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessReadOnly, Network: true}
	if got, want := Changes(prior, next), []string{"profile/agent", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes = %v, want %v", got, want)
	}
}

func TestAuthorityChangesOnMaxFixAttempts(t *testing.T) {
	cat := authorityFixture()
	cat.Workflows["flow"].Steps[1] = workflows.Step{ID: "check", Kind: workflows.StepCheck}
	hashes := make(map[string]bool)
	for _, attempts := range []int{0, 1, 2} {
		cat.Workflows["flow"].Steps[0].MaxFixAttempts = attempts
		hash, ok := Of(cat, "repo", "flow")
		if !ok || hashes[hash] {
			t.Fatalf("authority with max_fix_attempts=%d = %q, %t", attempts, hash, ok)
		}
		hashes[hash] = true
	}
}

func TestAuthorityRequiresConfiguredWorkflowProjectAndProfile(t *testing.T) {
	cat := authorityFixture()
	cat.Projects["other"] = workflows.Project{Root: "/other"}
	for _, pair := range [][2]string{{"missing", "flow"}, {"repo", "missing"}, {"other", "flow"}} {
		if hash, ok := Of(cat, pair[0], pair[1]); ok || hash != "" {
			t.Errorf("Authority(%q, %q) = %q, %t", pair[0], pair[1], hash, ok)
		}
	}
	delete(cat.Profiles, "agent")
	if hash, ok := Of(cat, "repo", "flow"); ok || hash != "" {
		t.Errorf("Authority with a missing profile = %q, %t", hash, ok)
	}
}

func TestAuthorityIgnoresLanguage(t *testing.T) {
	prior, next := authorityFixture(), authorityFixture()
	next.Language = workflows.LanguageSpanish
	if got := Changes(prior, next); len(got) != 0 {
		t.Fatalf("language changed authority: %v", got)
	}
	before, _ := Of(prior, "repo", "flow")
	after, _ := Of(next, "repo", "flow")
	if before != after {
		t.Fatalf("authority hash changed with language: %s != %s", before, after)
	}
}

func TestAuthorityIgnoresRetention(t *testing.T) {
	prior, next := authorityFixture(), authorityFixture()
	next.Retention = workflows.Retention{MaxAge: time.Hour, MaxBytes: 1}
	if got := Changes(prior, next); len(got) != 0 {
		t.Fatalf("retention changed authority: %v", got)
	}
	before, _ := Of(prior, "repo", "flow")
	after, _ := Of(next, "repo", "flow")
	if before != after {
		t.Fatalf("authority hash changed with retention: %s != %s", before, after)
	}
}

func TestAuthorityChangesOnMaxRevisions(t *testing.T) {
	cat := authorityFixture()
	hashes := make(map[string]bool)
	for _, limit := range []int{0, 1, 2} {
		cat.Workflows["flow"].Steps[1].MaxRevisions = limit
		hash, ok := Of(cat, "repo", "flow")
		if !ok || hashes[hash] {
			t.Fatalf("authority with max_revisions=%d = %q, %t", limit, hash, ok)
		}
		hashes[hash] = true
	}
}

func TestAuthorityChangesOnOutput(t *testing.T) {
	cat := authorityFixture()
	hashes := make(map[string]bool)
	for _, out := range []*workflows.Output{
		nil,
		{Fields: []workflows.Input{{Name: "verdict", Type: workflows.InputBoolean}}},
		{Fields: []workflows.Input{{Name: "verdict", Type: workflows.InputInteger}}},
		{Fields: []workflows.Input{{Name: "verdict", Type: workflows.InputBoolean}}, MaxBytes: 1024},
	} {
		cat.Workflows["flow"].Steps[0].Output = out
		hash, ok := Of(cat, "repo", "flow")
		if !ok || hashes[hash] {
			t.Fatalf("authority with output %+v = %q, %t", out, hash, ok)
		}
		hashes[hash] = true
	}
}

func TestAuthorityChangesOnProfileLimits(t *testing.T) {
	turns, output := authorityFixture(), authorityFixture()
	turns.Profiles["agent"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessReadOnly, MaxTurns: 5}
	output.Profiles["agent"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessReadOnly, MaxOutputBytes: 5}
	want := []string{"profile/agent", "workflow/flow/repo"}
	if got := Changes(authorityFixture(), turns); !reflect.DeepEqual(got, want) {
		t.Fatalf("max_turns: Changes = %v, want %v", got, want)
	}
	// The limits are keyed, so equal numbers in different limits hash differently.
	if got := Changes(turns, output); !reflect.DeepEqual(got, want) {
		t.Fatalf("max_turns vs max_output_bytes: Changes = %v, want %v", got, want)
	}
}

func TestAuthorityChangesOnSkills(t *testing.T) {
	next := authorityFixture()
	next.Profiles["agent"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessReadOnly, Skills: []skills.Skill{{Name: "review", Description: "Review changes."}}}
	if got, want := Changes(authorityFixture(), next), []string{"profile/agent", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes = %v, want %v", got, want)
	}
}

func TestAuthorityIgnoresFreshSession(t *testing.T) {
	a, b := authorityFixture(), authorityFixture()
	w := b.Workflows["flow"]
	w.FreshSession = true
	w.Steps[0].FreshSession = true
	b.Workflows["flow"] = w
	before, _ := Of(a, "repo", "flow")
	after, _ := Of(b, "repo", "flow")
	if before != after {
		t.Fatal("fresh session changed authority")
	}
}

func TestProfileAuthorityContinuationLimit(t *testing.T) {
	base := workflows.Profile{Adapter: "fake", Access: workflows.AccessReadOnly}
	enabled := base
	enabled.MaxContinues = 1
	if reflect.DeepEqual(profileAuthority(base), profileAuthority(enabled)) {
		t.Fatal("continuation limit must affect profile authority")
	}
}

func TestAuthorityChangesOnRevise(t *testing.T) {
	cat := authorityFixture()
	base, _ := Of(cat, "repo", "flow")
	cat.Workflows["flow"].Steps[1].Revise = "agent"
	revised, ok := Of(cat, "repo", "flow")
	if !ok || revised == base {
		t.Fatalf("authority with revise = %q, base %q", revised, base)
	}
	cat.Workflows["flow"].Steps[1].Revise = ""
	if again, _ := Of(cat, "repo", "flow"); again != base {
		t.Fatalf("authority without revise = %q, want %q", again, base)
	}
}

func TestAuthorityCoversAllowEmpty(t *testing.T) {
	prior := authorityFixture()
	prior.Workflows["flow"].Steps[0].AllowEmpty = true
	next := authorityFixture()
	if got, want := Changes(prior, next), []string{"workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes = %v, want %v", got, want)
	}
}

func TestAuthorityChangesOnRework(t *testing.T) {
	cat := authorityFixture()
	base, _ := Of(cat, "repo", "flow")
	seen := map[string]bool{base: true}
	for _, rework := range []workflows.Rework{
		{Step: "agent", Field: "verdict", Equals: "changes", MaxRounds: 2},
		{Step: "agent", Field: "verdict", Equals: "changes", MaxRounds: 3},
		{Step: "agent", Field: "verdict", Equals: "blocked", MaxRounds: 3},
		{Step: "agent", Field: "decision", Equals: "blocked", MaxRounds: 3},
	} {
		cat.Workflows["flow"].Steps[0].Rework = &rework
		hash, ok := Of(cat, "repo", "flow")
		if !ok || seen[hash] {
			t.Fatalf("authority with rework %+v = %q, %t; want a new hash", rework, hash, ok)
		}
		seen[hash] = true
	}
	cat.Workflows["flow"].Steps[0].Rework = nil
	if again, _ := Of(cat, "repo", "flow"); again != base {
		t.Fatalf("authority without rework = %q, want %q", again, base)
	}
}

func TestAuthorityChangesOnCheckLint(t *testing.T) {
	base := workflows.Command{Argv: []string{"golangci-lint", "run"}, Timeout: time.Minute}
	changed := []string{"project/repo", "workflow/flow/repo"}
	tests := []struct {
		name        string
		prior, next workflows.Command
		want        []string
	}{
		{"unchanged", workflows.Command{}, workflows.Command{}, []string{}},
		{"same lint", base, base, []string{}},
		{"added", workflows.Command{}, base, changed},
		{"removed", base, workflows.Command{}, changed},
		{"argv", base, workflows.Command{Argv: []string{"golangci-lint", "run", "./..."}, Timeout: time.Minute}, changed},
		{"timeout", base, workflows.Command{Argv: base.Argv, Timeout: 2 * time.Minute}, changed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			with := func(lint workflows.Command) workflows.Catalog {
				cat := authorityFixture()
				project := cat.Projects["repo"]
				project.Check = workflows.Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute}
				project.Lint = lint
				cat.Projects["repo"] = project
				return cat
			}
			if got := Changes(with(tt.prior), with(tt.next)); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Changes = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestProjectAuthorityLint(t *testing.T) {
	check := workflows.Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute}
	tests := []struct {
		name string
		lint workflows.Command
		want string
	}{
		{"none keeps the previous bytes", workflows.Command{}, `{"root":"/repo","check":{"argv":["go","test","./..."],"timeout":"1m0s"}}`},
		{"lint", workflows.Command{Argv: []string{"golangci-lint", "run"}, Timeout: 5 * time.Minute}, `{"root":"/repo","check":{"argv":["go","test","./..."],"timeout":"1m0s"},"lint":{"argv":["golangci-lint","run"],"timeout":"5m0s"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(projectAuthority(workflows.Project{Root: "/repo", Check: check, Lint: tt.lint}))
			if err != nil || string(got) != tt.want {
				t.Fatalf("projectAuthority = %s, %v, want %s", got, err, tt.want)
			}
		})
	}
}

func TestCheckMaxParallelAuthority(t *testing.T) {
	check := func(limit int) workflows.Command {
		return workflows.Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute, MaxParallel: limit}
	}
	t.Run("bytes", func(t *testing.T) {
		tests := []struct {
			name  string
			limit int
			want  string
		}{
			{"omitted keeps the previous bytes", 0, `{"root":"/repo","check":{"argv":["go","test","./..."],"timeout":"1m0s"}}`},
			{"one keeps the previous bytes", 1, `{"root":"/repo","check":{"argv":["go","test","./..."],"timeout":"1m0s"}}`},
			{"two", 2, `{"root":"/repo","check":{"argv":["go","test","./..."],"timeout":"1m0s","max_parallel":2}}`},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := json.Marshal(projectAuthority(workflows.Project{Root: "/repo", Check: check(tt.limit)}))
				if err != nil || string(got) != tt.want {
					t.Fatalf("projectAuthority = %s, %v, want %s", got, err, tt.want)
				}
			})
		}
	})
	t.Run("changes", func(t *testing.T) {
		changed := []string{"project/repo", "workflow/flow/repo"}
		tests := []struct {
			name        string
			prior, next int
			want        []string
		}{
			{"omitted and one are the same", 0, 1, []string{}},
			{"raised", 1, 2, changed},
			{"lowered", 3, 2, changed},
			{"unchanged", 2, 2, []string{}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				with := func(limit int) workflows.Catalog {
					cat := authorityFixture()
					project := cat.Projects["repo"]
					project.Check = check(limit)
					cat.Projects["repo"] = project
					return cat
				}
				if got := Changes(with(tt.prior), with(tt.next)); !reflect.DeepEqual(got, tt.want) {
					t.Fatalf("Changes = %v, want %v", got, tt.want)
				}
			})
		}
	})
}

func TestBaseBranchAuthority(t *testing.T) {
	t.Parallel()
	for branch, want := range map[string]string{
		"":        `{"root":"/repo"}`,
		"develop": `{"root":"/repo","base_branch":"develop"}`,
	} {
		got, err := json.Marshal(projectAuthority(workflows.Project{Root: "/repo", BaseBranch: branch}))
		if err != nil || string(got) != want {
			t.Errorf("projectAuthority(%q) = %s, %v, want %s", branch, got, err, want)
		}
	}
	prior, next := authorityFixture(), authorityFixture()
	next.Projects["repo"] = workflows.Project{Root: "/repo", BaseBranch: "develop"}
	if got, want := Changes(prior, next), []string{"project/repo", "workflow/flow/repo"}; !slices.Equal(got, want) {
		t.Errorf("Changes = %v, want %v", got, want)
	}
	// A running task already has its workspace, so its steps may go on.
	if !SameStep(prior, next, "repo", "flow", "agent") {
		t.Error("base_branch holds the next step of a running task")
	}
}

// TestExistingAuthorityUnchanged pins the hash of a workflow without decisions.
// A change of it would stop every stored task for a repin and supersede its approvals.
func TestExistingAuthorityUnchanged(t *testing.T) {
	t.Parallel()
	cat := roleAuthorityFixture()
	cat.Projects["repo"] = workflows.Project{Root: "/repo", BaseBranch: "main", Check: workflows.Command{Argv: []string{"make", "test"}, Timeout: time.Minute}}
	cat.Workflows["flow"] = workflows.Workflow{Projects: []string{"repo"}, Steps: []workflows.Step{
		{ID: "write", Kind: workflows.StepAgent, Profile: "editor", MaxFixAttempts: 2, AllowEmpty: true},
		{ID: "write.check", Kind: workflows.StepCheck},
		{ID: "judge", Kind: workflows.StepAgent, Role: "worker", From: []string{"write"}, Output: &workflows.Output{Fields: []workflows.Input{
			{Name: "verdict", Type: workflows.InputString, Required: true, MaxBytes: 10, Enum: []string{"approve", "changes"}}, {Name: "score", Type: workflows.InputInteger},
		}}, Rework: &workflows.Rework{Step: "write", Field: "verdict", Equals: "changes", MaxRounds: 2}},
		{ID: "review", Kind: workflows.StepApproval, Of: []string{"write", "judge"}, MaxRevisions: 3, Revise: "write", Judge: "judge"},
	}}
	const want = "eedf0bc8a4166412b468bc14754b5a2fa384c3a439b470b335e1ac0c08b1b81c"
	if got, ok := Of(cat, "repo", "flow"); !ok || got != want {
		t.Errorf("authority = %s, %t, want %s", got, ok, want)
	}
}

func TestRuleEditChangesAuthority(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		edit func(steps []workflows.Step, d *workflows.Decision)
		want bool
	}{
		{"nothing", func([]workflows.Step, *workflows.Decision) {}, false},
		{"label", func(_ []workflows.Step, d *workflows.Decision) { d.Paths[0].Label = "Large invoice" }, false},
		{"spelled default match", func(_ []workflows.Step, d *workflows.Decision) { d.Paths[0].Rules.Match = rules.MatchAll }, false},
		{"match", func(_ []workflows.Step, d *workflows.Decision) { d.Paths[0].Rules.Match = rules.MatchAny }, true},
		{"value", func(_ []workflows.Step, d *workflows.Decision) { d.Paths[0].Rules.Rules[1].Value = "5000" }, true},
		{"comparison", func(_ []workflows.Step, d *workflows.Decision) { d.Paths[0].Rules.Rules[1].Is = "less_than" }, true},
		{"finish", func(_ []workflows.Step, d *workflows.Decision) { d.Paths[1].Finish = false }, true},
		{"path name", func(_ []workflows.Step, d *workflows.Decision) { d.Paths[1].Name = "complaint" }, true},
		{"path order", func(_ []workflows.Step, d *workflows.Decision) { d.Paths[0], d.Paths[1] = d.Paths[1], d.Paths[0] }, true},
		{"unknown", func(_ []workflows.Step, d *workflows.Decision) { d.Unknown = "big" }, true},
		{"step moved out of the path", func(steps []workflows.Step, _ *workflows.Decision) { steps[2].In = workflows.Branch{} }, true},
		{"step moved to another path", func(steps []workflows.Step, _ *workflows.Decision) { steps[2].In.Path = "claim" }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			next := decisionCatalog()
			steps := next.Workflows["flow"].Steps
			tt.edit(steps, steps[1].Decision)
			if got := len(Changes(decisionCatalog(), next)) > 0; got != tt.want {
				t.Errorf("authority changed = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestRailsStayOutOfAuthority(t *testing.T) {
	cat := authorityFixture()
	before, _ := Of(cat, "repo", "flow")
	cat.Rails = workflows.Rails{Approval: workflows.ApprovalRails{Policy: workflows.ApprovalNever, Timeout: 5 * time.Hour}, Paths: workflows.PathRails{Deny: []string{"x"}}}
	project := cat.Projects["repo"]
	project.Rails.Diff.MaxLines = 10
	cat.Projects["repo"] = project
	flow := cat.Workflows["flow"]
	flow.Rails.Budgets.TasksPerDay = 1
	cat.Workflows["flow"] = flow
	after, _ := Of(cat, "repo", "flow")
	if before != after {
		t.Fatal("rails changed workflow authority")
	}
	if changes := Changes(authorityFixture(), cat); len(changes) != 0 {
		t.Fatalf("Changes = %q", changes)
	}
}

func TestTriggerAuthorityChanges(t *testing.T) {
	prior := workflows.Trigger{Source: "schedule", Project: "repo", Workflow: "review",
		Cron: "0 9 * * *", Timezone: "UTC", CatchUp: "once",
		Inputs: map[string]string{"brief": "{{.slot}}"}, Limits: workflows.TriggerLimits{MaxOpen: 3},
		Conditions: triggers.Conditions{Rules: []triggers.Rule{{Field: "title", Is: "contains", Value: "release"}}}}
	with := func(trigger workflows.Trigger) workflows.Catalog {
		return workflows.Catalog{Triggers: map[string]workflows.Trigger{"review": trigger}}
	}
	for _, tt := range []struct {
		name   string
		change func(*workflows.Trigger)
		widens bool
	}{
		{"same", func(*workflows.Trigger) {}, false},
		{"target", func(t *workflows.Trigger) { t.Workflow = "deliver" }, true},
		{"mapping", func(t *workflows.Trigger) { t.Inputs = map[string]string{"brief": "new brief"} }, true},
		{"time", func(t *workflows.Trigger) { t.Cron = "0 8 * * *" }, true},
		{"branch", func(t *workflows.Trigger) { t.Branch = "develop" }, true},
		{"all", func(t *workflows.Trigger) { t.CatchUp = "all" }, true},
		{"skip", func(t *workflows.Trigger) { t.CatchUp = "skip" }, false},
		{"unlimited", func(t *workflows.Trigger) { t.Limits.MaxOpen = 0 }, true},
		{"raise limit", func(t *workflows.Trigger) { t.Limits.MaxOpen++ }, true},
		{"lower limit", func(t *workflows.Trigger) { t.Limits.MaxOpen-- }, false},
		{"same conditions", func(t *workflows.Trigger) { t.Conditions.Rules = slices.Clone(t.Conditions.Rules) }, false},
		{"other conditions", func(t *workflows.Trigger) { t.Conditions.Match = triggers.MatchAny }, true},
		{"no conditions", func(t *workflows.Trigger) { t.Conditions = triggers.Conditions{} }, true},
		{"set limit", func(t *workflows.Trigger) { t.Limits.MaxPerHour = 2 }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next := prior
			tt.change(&next)
			got := Changes(with(prior), with(next))
			var want []string
			if tt.widens {
				want = []string{"trigger/review"}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("changes = %v, want %v", got, want)
			}
		})
	}
}

func TestWebhooksAuthorityChanges(t *testing.T) {
	t.Parallel()
	computer := workflows.Webhooks{Reach: workflows.ReachComputer, Port: workflows.DefaultWebhookPort}
	network := workflows.Webhooks{Reach: workflows.ReachNetwork, Port: workflows.DefaultWebhookPort}
	outside := workflows.Webhooks{Reach: workflows.ReachOutside, Port: workflows.DefaultWebhookPort, PublicURL: "https://name.example.com"}
	moved, renamed := computer, outside
	moved.Port++
	renamed.PublicURL = "https://other.example.com"
	for _, tt := range []struct {
		name        string
		prior, next workflows.Webhooks
		want        []string
	}{
		{"still off", workflows.Webhooks{}, workflows.Webhooks{}, nil},
		{"on", workflows.Webhooks{}, computer, []string{"webhooks/computer"}},
		{"the same", network, network, nil},
		{"to the network", computer, network, []string{"webhooks/network"}},
		{"to the outside", network, outside, []string{"webhooks/outside"}},
		{"another port", computer, moved, []string{"webhooks/computer"}},
		{"another address", outside, renamed, []string{"webhooks/outside"}},
		{"off", outside, workflows.Webhooks{}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := Changes(workflows.Catalog{Webhooks: tt.prior}, workflows.Catalog{Webhooks: tt.next}); !slices.Equal(got, tt.want) {
				t.Fatalf("changes = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestToolChangesAuthority(t *testing.T) {
	c := workflows.Catalog{
		Projects: map[string]workflows.Project{"p": {}},
		Profiles: map[string]workflows.Profile{"dev": {Tools: []string{"a"}}},
		Workflows: map[string]workflows.Workflow{
			"w": {Projects: []string{"p"}, Steps: []workflows.Step{{ID: "s", Kind: workflows.StepAgent, Profile: "dev"}}},
			"x": {Projects: []string{"p"}},
		},
		Tools: []workflows.Tool{{Name: "a", Kind: "script"}},
	}
	of := func(workflow string) string {
		digest, _ := Of(c, "p", workflow)
		return digest
	}
	with, without := of("w"), of("x")
	c.Tools[0].Argv = []string{"/bin/x"}
	if of("w") == with {
		t.Error("a change of a tool did not change the workflow that uses it")
	}
	if of("x") != without {
		t.Error("a change of a tool changed a workflow that does not use it")
	}
}

func TestAuthorityIgnoresWakeKindOrder(t *testing.T) {
	catalog := func(on ...string) workflows.Catalog {
		return workflows.Catalog{
			Projects: map[string]workflows.Project{"repo": {}},
			Workflows: map[string]workflows.Workflow{"coordinate": {Projects: []string{"repo"}, Steps: []workflows.Step{
				{ID: "coordinate", Kind: workflows.StepAgent, Wake: &workflows.Wake{On: on, MaxWakes: 3}},
			}}},
		}
	}
	first, ok := Of(catalog(workflows.MailboxChildFinished, workflows.MailboxChildFailed), "repo", "coordinate")
	second, _ := Of(catalog(workflows.MailboxChildFailed, workflows.MailboxChildFinished), "repo", "coordinate")
	narrower, _ := Of(catalog(workflows.MailboxChildFailed), "repo", "coordinate")
	if !ok || first != second || first == narrower {
		t.Fatalf("authority = %s, %s, %s", first, second, narrower)
	}
}

func decisionCatalog() workflows.Catalog {
	cat := authorityFixture()
	d := workflows.Decision{Paths: []workflows.Path{
		{Name: "big", Label: "Big invoice", Rules: rules.Set{Rules: []rules.Rule{
			{Field: "classify.kind", Is: "equals", Value: "invoice"}, {Field: "classify.amount", Is: "greater_than", Value: "1000"}}}},
		{Name: "claim", Rules: rules.Set{Rules: []rules.Rule{{Field: "classify.kind", Is: "equals", Value: "claim"}}}, Finish: true},
		{Name: workflows.ElsePath},
	}}
	cat.Workflows["flow"] = workflows.Workflow{Projects: []string{"repo"}, Steps: []workflows.Step{
		{ID: "classify", Kind: workflows.StepAgent, Profile: "agent"},
		{ID: "route", Kind: workflows.StepDecision, Decision: &d},
		{ID: "check-invoice", Kind: workflows.StepAgent, Profile: "agent", In: workflows.Branch{Decision: "route", Path: "big"}},
		{ID: "review", Kind: workflows.StepApproval, Of: []string{"classify"}},
	}}
	return cat
}

func TestWorkflowSendAuthority(t *testing.T) {
	t.Parallel()
	fixture := func() workflows.Catalog {
		cfg := authorityFixture()
		flow := cfg.Workflows["flow"]
		flow.Steps = append(flow.Steps, workflows.Step{ID: "send", Kind: workflows.StepWorkflow, Send: &workflows.Send{Workflow: "child"}, With: map[string]workflows.Value{"task": {From: "task.id"}}})
		cfg.Workflows["flow"] = flow
		return cfg
	}
	prior := fixture()
	for _, edit := range []func(*workflows.Step){
		func(s *workflows.Step) { s.Send.Workflow = "other" },
		func(s *workflows.Step) { s.Send.Project = "other" },
		func(s *workflows.Step) { s.Send.ForEach = "split.tasks" },
		func(s *workflows.Step) { s.Send.Wait = new(false) },
		func(s *workflows.Step) { s.Send.OnFailure = "continue" },
		func(s *workflows.Step) { s.With["task"] = workflows.Value{From: "task.project"} },
	} {
		next := fixture()
		steps := next.Workflows["flow"].Steps
		edit(&steps[len(steps)-1])
		if SameStep(prior, next, "repo", "flow", "send") {
			t.Fatal("changed send still has the same authority")
		}
	}
	for name, write := range map[string]func(*workflows.Send){
		"wait":       func(send *workflows.Send) { send.Wait = new(true) },
		"on_failure": func(send *workflows.Send) { send.OnFailure = "stop" },
	} {
		defaults := fixture()
		steps := defaults.Workflows["flow"].Steps
		write(steps[len(steps)-1].Send)
		if !SameStep(prior, defaults, "repo", "flow", "send") {
			t.Errorf("writing the default %s changed the authority of a send", name)
		}
	}
}

func TestParallelAuthority(t *testing.T) {
	t.Parallel()
	fixture := func() workflows.Catalog {
		cat := roleAuthorityFixture()
		cat.Tools = []workflows.Tool{{Name: "tell", Kind: "code"}}
		cat.Workflows["flow"] = workflows.Workflow{Projects: []string{"repo"}, Steps: []workflows.Step{
			{ID: "join", Kind: workflows.StepParallel, Send: &workflows.Send{ForEach: "join"}, Parallel: []workflows.ParallelBranch{
				{Name: "a", Label: "A", Steps: []workflows.Step{{ID: "work", Kind: workflows.StepAgent, Role: "worker"}}},
				{Name: "b", Steps: []workflows.Step{{ID: "send", Kind: workflows.StepTool, Tool: "tell"}}},
			}},
		}}
		return cat
	}
	prior := fixture()
	before, ok := Of(prior, "repo", "flow")
	if !ok {
		t.Fatal("no authority")
	}
	branches := func(cat workflows.Catalog) []workflows.ParallelBranch { return cat.Workflows["flow"].Steps[0].Parallel }
	for _, tt := range []struct {
		name string
		edit func(workflows.Catalog)
		// whole and step say whether the workflow and its parallel step keep
		// their authority.
		whole, step bool
	}{
		{"nothing", func(workflows.Catalog) {}, true, true},
		{"label", func(c workflows.Catalog) { branches(c)[0].Label = "Other" }, true, true},
		{"name", func(c workflows.Catalog) { branches(c)[0].Name = "other" }, false, false},
		{"default on_failure", func(c workflows.Catalog) { c.Workflows["flow"].Steps[0].Send.OnFailure = "stop" }, true, true},
		{"on_failure", func(c workflows.Catalog) { c.Workflows["flow"].Steps[0].Send.OnFailure = "continue" }, false, false},
		{"step moved to the other branch", func(c workflows.Catalog) {
			list := branches(c)
			list[1].Steps = append(slices.Clone(list[0].Steps), list[1].Steps...)
			list[0].Steps = nil
		}, false, false},
		{"access of a member", func(c workflows.Catalog) {
			c.Profiles["agent"] = workflows.Profile{Adapter: "fake", Access: workflows.AccessEditAndRun}
		}, false, false},
		{"tool of a branch", func(c workflows.Catalog) { c.Tools[0].Argv = []string{"other"} }, false, false},
		{"member gone", func(c workflows.Catalog) { delete(c.Team, "ada") }, false, false},
		// The tasks pinned to prior never run as the new member.
		{"new member", func(c workflows.Catalog) { c.Team["zoe"] = workflows.TeamMember{Profile: "agent", Role: "worker"} }, false, true},
	} {
		next := fixture()
		tt.edit(next)
		after, _ := Of(next, "repo", "flow")
		if (after == before) != tt.whole {
			t.Errorf("%s: workflow keeps its authority = %v, want %v", tt.name, after == before, tt.whole)
		}
		if got := SameStep(prior, next, "repo", "flow", "join"); got != tt.step {
			t.Errorf("%s: step keeps its authority = %v, want %v", tt.name, got, tt.step)
		}
	}
	child, ok := Of(prior, "repo", "parallel/flow/join/a/A")
	if other, _ := Of(prior, "repo", "parallel/flow/join/b/b"); !ok || child == before || child == other {
		t.Error("a branch does not have an authority of its own")
	}
	if !SameStep(prior, fixture(), "repo", "parallel/flow/join/a/A", "work") {
		t.Error("the step of a branch lost its authority")
	}
}
