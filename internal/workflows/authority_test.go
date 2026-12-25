package workflows

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
)

func authorityFixture() Catalog {
	return Catalog{
		Projects: map[string]Project{"repo": {Root: "/repo"}},
		Rails:    Rails{Approval: ApprovalRails{Timeout: time.Hour}},
		Profiles: map[string]Profile{"agent": {Adapter: "fake", Access: AccessReadOnly}},
		Workflows: map[string]Workflow{
			"flow": {Projects: []string{"repo"}, Steps: []Step{
				{ID: "agent", Kind: StepAgent, Profile: "agent"},
				{ID: "review", Kind: StepApproval, Of: []string{"agent"}},
			}},
		},
	}
}

func roleAuthorityFixture() Catalog {
	cat := authorityFixture()
	cat.Profiles["editor"] = Profile{Adapter: "fake", Access: AccessEdit}
	cat.Profiles["alternate"] = cat.Profiles["agent"]
	cat.Team = map[string]TeamMember{
		"grace": {Profile: "editor", Role: "worker"},
		"ada":   {Profile: "agent", Role: "worker"},
		"lin":   {Profile: "agent", Role: "unused"},
	}
	cat.Workflows["flow"].Steps[0] = Step{ID: "agent", Kind: StepAgent, Role: "worker"}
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
		edit func(Catalog)
		want []string
	}{
		{"add member with shared profile", func(c Catalog) { c.Team["sam"] = c.Team["ada"] }, []string{"workflow/flow/repo"}},
		{"remove member", func(c Catalog) { delete(c.Team, "ada") }, []string{"workflow/flow/repo"}},
		{"rename member", func(c Catalog) {
			c.Team["sam"] = c.Team["ada"]
			delete(c.Team, "ada")
		}, []string{"workflow/flow/repo"}},
		{"move member to unused role", func(c Catalog) {
			c.Team["ada"] = TeamMember{Profile: "agent", Role: "unused"}
		}, []string{"workflow/flow/repo"}},
		{"switch to profile with equal permissions", func(c Catalog) {
			c.Team["ada"] = TeamMember{Profile: "alternate", Role: "worker"}
		}, []string{"workflow/flow/repo"}},
		{"change member profile permissions", func(c Catalog) {
			c.Profiles["editor"] = Profile{Adapter: "fake", Access: AccessEdit, Network: true}
		}, []string{"profile/editor", "workflow/flow/repo"}},
		{"add an alternate adapter", func(c Catalog) {
			c.Profiles["editor"] = Profile{Adapter: "fake", Access: AccessEdit, Alternates: []Choice{{Adapter: "codex"}}}
		}, []string{"profile/editor", "workflow/flow/repo"}},
		{"change how the adapters share the work", func(c Catalog) {
			c.Profiles["editor"] = Profile{Adapter: "fake", Access: AccessEdit, AdapterStrategy: ModelRotate}
		}, nil},
		{"toggle cross provider", func(c Catalog) { c.Workflows["flow"].Steps[0].CrossProvider = true }, []string{"workflow/flow/repo"}},
		{"change member description", func(c Catalog) {
			c.Team["ada"] = TeamMember{Profile: "agent", Role: "worker", Description: "Reviews changes."}
		}, nil},
		{"change member max parallel", func(c Catalog) {
			c.Team["ada"] = TeamMember{Profile: "agent", Role: "worker", MaxParallel: 2}
		}, nil},
		{"change unused role member", func(c Catalog) {
			c.Team["lin"] = TeamMember{Profile: "editor", Role: "unused"}
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next := roleAuthorityFixture()
			tt.edit(next)
			if got := AuthorityChanges(prior, next); !slices.Equal(got, tt.want) {
				t.Fatalf("AuthorityChanges = %v, want %v", got, tt.want)
			}
		})
	}
}

func stepAuthorityFixture() Catalog {
	cat := roleAuthorityFixture()
	cat.Tools = []Tool{{Name: "docs", Kind: "mcp", Expose: []string{"search"}}, {Name: "notes", Kind: "hub"}}
	cat.Profiles["editor"] = Profile{Adapter: "fake", Access: AccessEdit, Tools: []string{"docs.search"}}
	flow := cat.Workflows["flow"]
	flow.Steps = []Step{flow.Steps[0], {ID: "verify", Kind: StepCheck}, {ID: "review", Kind: StepApproval, Of: []string{"agent"}}}
	cat.Workflows["flow"] = flow
	return cat
}

func TestSameStepAuthority(t *testing.T) {
	prior := stepAuthorityFixture()
	for _, tt := range []struct {
		name string
		step string
		edit func(Catalog)
		want bool
	}{
		{"unchanged", "agent", func(Catalog) {}, true},
		{"member joins the role", "agent", func(c Catalog) { c.Team["sam"] = c.Team["ada"] }, true},
		{"unused role member changes", "agent", func(c Catalog) { c.Team["lin"] = TeamMember{Profile: "editor", Role: "unused"} }, true},
		{"new workflow", "agent", func(c Catalog) { c.Workflows["other"] = c.Workflows["flow"] }, true},
		{"ungranted tool changes", "agent", func(c Catalog) { c.Tools[1].Effect = true }, true},
		{"check command changes outside a check step", "agent", func(c Catalog) {
			c.Projects["repo"] = Project{Root: "/repo", Check: Command{Argv: []string{"make"}}}
		}, true},
		{"later step changes", "agent", func(c Catalog) { c.Workflows["flow"].Steps[2].MaxRevisions = 3 }, true},
		{"rework is added", "agent", func(c Catalog) {
			c.Workflows["flow"].Steps[0].Rework = &Rework{Step: "agent", Field: "verdict", Equals: "changes", MaxRounds: 2}
		}, false},
		{"member leaves", "agent", func(c Catalog) { delete(c.Team, "ada") }, false},
		{"member changes role", "agent", func(c Catalog) { c.Team["ada"] = TeamMember{Profile: "agent", Role: "unused"} }, false},
		{"member profile widens", "agent", func(c Catalog) {
			c.Profiles["editor"] = Profile{Adapter: "fake", Access: AccessEdit, Network: true, Tools: []string{"docs.search"}}
		}, false},
		{"granted tool changes", "agent", func(c Catalog) { c.Tools[0].Command = "docs-server" }, false},
		{"project root moves", "review", func(c Catalog) { c.Projects["repo"] = Project{Root: "/moved"} }, false},
		{"check command changes", "verify", func(c Catalog) {
			c.Projects["repo"] = Project{Root: "/repo", Check: Command{Argv: []string{"make"}}}
		}, false},
		{"step removed", "review", func(c Catalog) {
			flow := c.Workflows["flow"]
			flow.Steps = flow.Steps[:2]
			c.Workflows["flow"] = flow
		}, false},
		{"project no longer allowed", "agent", func(c Catalog) {
			flow := c.Workflows["flow"]
			flow.Projects = []string{"other"}
			c.Workflows["flow"] = flow
		}, false},
		{"unknown step", "missing", func(Catalog) {}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			next := stepAuthorityFixture()
			tt.edit(next)
			if got := SameStepAuthority(prior, next, "repo", "flow", tt.step); got != tt.want {
				t.Fatalf("SameStepAuthority(%s) = %t, want %t", tt.step, got, tt.want)
			}
		})
	}
}

func TestAuthorityRequiresRoleMembersAndTheirProfiles(t *testing.T) {
	cat := roleAuthorityFixture()
	delete(cat.Profiles, "editor")
	if hash, ok := Authority(cat, "repo", "flow"); ok || hash != "" {
		t.Errorf("Authority with a missing role member profile = %q, %t", hash, ok)
	}
	cat.Workflows["flow"].Steps[0].Role = "missing"
	if hash, ok := Authority(cat, "repo", "flow"); ok || hash != "" {
		t.Errorf("Authority with a missing role = %q, %t", hash, ok)
	}
}

func TestAuthorityOfProjectCommands(t *testing.T) {
	prior := authorityFixture()
	project := prior.Projects["repo"]
	project.Check = Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute}
	prior.Projects["repo"] = project
	// This digest uses the canonical check encoding before Format was added,
	// without the approval timeout, which moved to rails.
	const want = "c25098d89502c6b232fbc5266c79e7b0bb50f0dc54f629fa5a9a527195383337"
	if got, ok := Authority(prior, "repo", "flow"); !ok || got != want {
		t.Fatalf("authority with omitted format = %q, %t, want %s", got, ok, want)
	}

	for name, change := range map[string]func(*Project){
		"check format":  func(p *Project) { p.Check.Format = CheckFormatGoTest },
		"setup":         func(p *Project) { p.Setup.Argv = []string{"npm", "ci"} },
		"setup timeout": func(p *Project) { p.Setup = Command{Argv: []string{"npm", "ci"}, Timeout: time.Hour} },
	} {
		next, changed := authorityFixture(), project
		change(&changed)
		next.Projects["repo"] = changed
		if got, want := AuthorityChanges(prior, next), []string{"project/repo", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: AuthorityChanges = %v, want %v", name, got, want)
		}
	}
}

func TestAuthorityChanges(t *testing.T) {
	prior, next := authorityFixture(), authorityFixture()
	next.Profiles["agent"] = Profile{Adapter: "fake", Access: AccessReadOnly, Instructions: "Revised"}
	next.Workflows["flow"].Steps[0].Prompt = "Revised prompt"
	if got := AuthorityChanges(prior, next); len(got) != 0 {
		t.Fatalf("instruction and prompt changes changed authority: %v", got)
	}
	next.Profiles["agent"] = Profile{Adapter: "fake", Access: AccessEdit}
	next.Projects["repo"] = Project{Root: "/another-repo"}
	if got, want := AuthorityChanges(prior, next), []string{"profile/agent", "project/repo", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityChanges = %v, want %v", got, want)
	}
}

func TestAuthorityChangesOnNetwork(t *testing.T) {
	prior, next := authorityFixture(), authorityFixture()
	next.Profiles["agent"] = Profile{Adapter: "fake", Access: AccessReadOnly, Network: true}
	if got, want := AuthorityChanges(prior, next), []string{"profile/agent", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityChanges = %v, want %v", got, want)
	}
}

func TestAuthorityChangesOnMaxFixAttempts(t *testing.T) {
	cat := authorityFixture()
	cat.Workflows["flow"].Steps[1] = Step{ID: "check", Kind: StepCheck}
	hashes := make(map[string]bool)
	for _, attempts := range []int{0, 1, 2} {
		cat.Workflows["flow"].Steps[0].MaxFixAttempts = attempts
		hash, ok := Authority(cat, "repo", "flow")
		if !ok || hashes[hash] {
			t.Fatalf("authority with max_fix_attempts=%d = %q, %t", attempts, hash, ok)
		}
		hashes[hash] = true
	}
}

func TestAuthorityRequiresConfiguredWorkflowProjectAndProfile(t *testing.T) {
	cat := authorityFixture()
	cat.Projects["other"] = Project{Root: "/other"}
	for _, pair := range [][2]string{{"missing", "flow"}, {"repo", "missing"}, {"other", "flow"}} {
		if hash, ok := Authority(cat, pair[0], pair[1]); ok || hash != "" {
			t.Errorf("Authority(%q, %q) = %q, %t", pair[0], pair[1], hash, ok)
		}
	}
	delete(cat.Profiles, "agent")
	if hash, ok := Authority(cat, "repo", "flow"); ok || hash != "" {
		t.Errorf("Authority with a missing profile = %q, %t", hash, ok)
	}
}

func TestAuthorityIgnoresLanguage(t *testing.T) {
	prior, next := authorityFixture(), authorityFixture()
	next.Language = LanguageSpanish
	if got := AuthorityChanges(prior, next); len(got) != 0 {
		t.Fatalf("language changed authority: %v", got)
	}
	before, _ := Authority(prior, "repo", "flow")
	after, _ := Authority(next, "repo", "flow")
	if before != after {
		t.Fatalf("authority hash changed with language: %s != %s", before, after)
	}
}

func TestAuthorityIgnoresRetention(t *testing.T) {
	prior, next := authorityFixture(), authorityFixture()
	next.Retention = Retention{MaxAge: time.Hour, MaxBytes: 1}
	if got := AuthorityChanges(prior, next); len(got) != 0 {
		t.Fatalf("retention changed authority: %v", got)
	}
	before, _ := Authority(prior, "repo", "flow")
	after, _ := Authority(next, "repo", "flow")
	if before != after {
		t.Fatalf("authority hash changed with retention: %s != %s", before, after)
	}
}

func TestAuthorityChangesOnMaxRevisions(t *testing.T) {
	cat := authorityFixture()
	hashes := make(map[string]bool)
	for _, limit := range []int{0, 1, 2} {
		cat.Workflows["flow"].Steps[1].MaxRevisions = limit
		hash, ok := Authority(cat, "repo", "flow")
		if !ok || hashes[hash] {
			t.Fatalf("authority with max_revisions=%d = %q, %t", limit, hash, ok)
		}
		hashes[hash] = true
	}
}

func TestAuthorityChangesOnOutput(t *testing.T) {
	cat := authorityFixture()
	hashes := make(map[string]bool)
	for _, out := range []*Output{
		nil,
		{Fields: []Input{{Name: "verdict", Type: InputBoolean}}},
		{Fields: []Input{{Name: "verdict", Type: InputInteger}}},
		{Fields: []Input{{Name: "verdict", Type: InputBoolean}}, MaxBytes: 1024},
	} {
		cat.Workflows["flow"].Steps[0].Output = out
		hash, ok := Authority(cat, "repo", "flow")
		if !ok || hashes[hash] {
			t.Fatalf("authority with output %+v = %q, %t", out, hash, ok)
		}
		hashes[hash] = true
	}
}

func TestAuthorityChangesOnProfileLimits(t *testing.T) {
	turns, output := authorityFixture(), authorityFixture()
	turns.Profiles["agent"] = Profile{Adapter: "fake", Access: AccessReadOnly, MaxTurns: 5}
	output.Profiles["agent"] = Profile{Adapter: "fake", Access: AccessReadOnly, MaxOutputBytes: 5}
	want := []string{"profile/agent", "workflow/flow/repo"}
	if got := AuthorityChanges(authorityFixture(), turns); !reflect.DeepEqual(got, want) {
		t.Fatalf("max_turns: AuthorityChanges = %v, want %v", got, want)
	}
	// The limits are keyed, so equal numbers in different limits hash differently.
	if got := AuthorityChanges(turns, output); !reflect.DeepEqual(got, want) {
		t.Fatalf("max_turns vs max_output_bytes: AuthorityChanges = %v, want %v", got, want)
	}
}

func TestAuthorityChangesOnSkills(t *testing.T) {
	next := authorityFixture()
	next.Profiles["agent"] = Profile{Adapter: "fake", Access: AccessReadOnly, Skills: []skills.Skill{{Name: "review", Description: "Review changes."}}}
	if got, want := AuthorityChanges(authorityFixture(), next), []string{"profile/agent", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityChanges = %v, want %v", got, want)
	}
}

func TestAuthorityIgnoresFreshSession(t *testing.T) {
	a, b := authorityFixture(), authorityFixture()
	w := b.Workflows["flow"]
	w.FreshSession = true
	w.Steps[0].FreshSession = true
	b.Workflows["flow"] = w
	before, _ := Authority(a, "repo", "flow")
	after, _ := Authority(b, "repo", "flow")
	if before != after {
		t.Fatal("fresh session changed authority")
	}
}

func TestProfileAuthorityContinuationLimit(t *testing.T) {
	base := Profile{Adapter: "fake", Access: AccessReadOnly}
	enabled := base
	enabled.MaxContinues = 1
	if reflect.DeepEqual(profileAuthority(base), profileAuthority(enabled)) {
		t.Fatal("continuation limit must affect profile authority")
	}
}

func TestAuthorityChangesOnRevise(t *testing.T) {
	cat := authorityFixture()
	base, _ := Authority(cat, "repo", "flow")
	cat.Workflows["flow"].Steps[1].Revise = "agent"
	revised, ok := Authority(cat, "repo", "flow")
	if !ok || revised == base {
		t.Fatalf("authority with revise = %q, base %q", revised, base)
	}
	cat.Workflows["flow"].Steps[1].Revise = ""
	if again, _ := Authority(cat, "repo", "flow"); again != base {
		t.Fatalf("authority without revise = %q, want %q", again, base)
	}
}

func TestAuthorityCoversAllowEmpty(t *testing.T) {
	prior := authorityFixture()
	prior.Workflows["flow"].Steps[0].AllowEmpty = true
	next := authorityFixture()
	if got, want := AuthorityChanges(prior, next), []string{"workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityChanges = %v, want %v", got, want)
	}
}

func TestAuthorityChangesOnRework(t *testing.T) {
	cat := authorityFixture()
	base, _ := Authority(cat, "repo", "flow")
	seen := map[string]bool{base: true}
	for _, rework := range []Rework{
		{Step: "agent", Field: "verdict", Equals: "changes", MaxRounds: 2},
		{Step: "agent", Field: "verdict", Equals: "changes", MaxRounds: 3},
		{Step: "agent", Field: "verdict", Equals: "blocked", MaxRounds: 3},
		{Step: "agent", Field: "decision", Equals: "blocked", MaxRounds: 3},
	} {
		cat.Workflows["flow"].Steps[0].Rework = &rework
		hash, ok := Authority(cat, "repo", "flow")
		if !ok || seen[hash] {
			t.Fatalf("authority with rework %+v = %q, %t; want a new hash", rework, hash, ok)
		}
		seen[hash] = true
	}
	cat.Workflows["flow"].Steps[0].Rework = nil
	if again, _ := Authority(cat, "repo", "flow"); again != base {
		t.Fatalf("authority without rework = %q, want %q", again, base)
	}
}

func TestAuthorityChangesOnCheckLint(t *testing.T) {
	base := Command{Argv: []string{"golangci-lint", "run"}, Timeout: time.Minute}
	changed := []string{"project/repo", "workflow/flow/repo"}
	tests := []struct {
		name        string
		prior, next Command
		want        []string
	}{
		{"unchanged", Command{}, Command{}, []string{}},
		{"same lint", base, base, []string{}},
		{"added", Command{}, base, changed},
		{"removed", base, Command{}, changed},
		{"argv", base, Command{Argv: []string{"golangci-lint", "run", "./..."}, Timeout: time.Minute}, changed},
		{"timeout", base, Command{Argv: base.Argv, Timeout: 2 * time.Minute}, changed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			with := func(lint Command) Catalog {
				cat := authorityFixture()
				project := cat.Projects["repo"]
				project.Check = Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute}
				project.Lint = lint
				cat.Projects["repo"] = project
				return cat
			}
			if got := AuthorityChanges(with(tt.prior), with(tt.next)); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("AuthorityChanges = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestProjectAuthorityLint(t *testing.T) {
	check := Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute}
	tests := []struct {
		name string
		lint Command
		want string
	}{
		{"none keeps the previous bytes", Command{}, `{"root":"/repo","check":{"argv":["go","test","./..."],"timeout":"1m0s"}}`},
		{"lint", Command{Argv: []string{"golangci-lint", "run"}, Timeout: 5 * time.Minute}, `{"root":"/repo","check":{"argv":["go","test","./..."],"timeout":"1m0s"},"lint":{"argv":["golangci-lint","run"],"timeout":"5m0s"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(projectAuthority(Project{Root: "/repo", Check: check, Lint: tt.lint}))
			if err != nil || string(got) != tt.want {
				t.Fatalf("projectAuthority = %s, %v, want %s", got, err, tt.want)
			}
		})
	}
}

func TestCheckMaxParallelAuthority(t *testing.T) {
	check := func(limit int) Command {
		return Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute, MaxParallel: limit}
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
				got, err := json.Marshal(projectAuthority(Project{Root: "/repo", Check: check(tt.limit)}))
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
				with := func(limit int) Catalog {
					cat := authorityFixture()
					project := cat.Projects["repo"]
					project.Check = check(limit)
					cat.Projects["repo"] = project
					return cat
				}
				if got := AuthorityChanges(with(tt.prior), with(tt.next)); !reflect.DeepEqual(got, tt.want) {
					t.Fatalf("AuthorityChanges = %v, want %v", got, tt.want)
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
		got, err := json.Marshal(projectAuthority(Project{Root: "/repo", BaseBranch: branch}))
		if err != nil || string(got) != want {
			t.Errorf("projectAuthority(%q) = %s, %v, want %s", branch, got, err, want)
		}
	}
	prior, next := authorityFixture(), authorityFixture()
	next.Projects["repo"] = Project{Root: "/repo", BaseBranch: "develop"}
	if got, want := AuthorityChanges(prior, next), []string{"project/repo", "workflow/flow/repo"}; !slices.Equal(got, want) {
		t.Errorf("AuthorityChanges = %v, want %v", got, want)
	}
	// A running task already has its workspace, so its steps may go on.
	if !SameStepAuthority(prior, next, "repo", "flow", "agent") {
		t.Error("base_branch holds the next step of a running task")
	}
}

// TestExistingAuthorityUnchanged pins the hash of a workflow without decisions.
// A change of it would stop every stored task for a repin and supersede its approvals.
func TestExistingAuthorityUnchanged(t *testing.T) {
	t.Parallel()
	cat := roleAuthorityFixture()
	cat.Projects["repo"] = Project{Root: "/repo", BaseBranch: "main", Check: Command{Argv: []string{"make", "test"}, Timeout: time.Minute}}
	cat.Workflows["flow"] = Workflow{Projects: []string{"repo"}, Steps: []Step{
		{ID: "write", Kind: StepAgent, Profile: "editor", MaxFixAttempts: 2, AllowEmpty: true},
		{ID: "write.check", Kind: StepCheck},
		{ID: "judge", Kind: StepAgent, Role: "worker", From: []string{"write"}, Output: &Output{Fields: []Input{
			{Name: "verdict", Type: InputString, Required: true, MaxBytes: 10, Enum: []string{"approve", "changes"}}, {Name: "score", Type: InputInteger},
		}}, Rework: &Rework{Step: "write", Field: "verdict", Equals: "changes", MaxRounds: 2}},
		{ID: "review", Kind: StepApproval, Of: []string{"write", "judge"}, MaxRevisions: 3, Revise: "write", Judge: "judge"},
	}}
	const want = "eedf0bc8a4166412b468bc14754b5a2fa384c3a439b470b335e1ac0c08b1b81c"
	if got, ok := Authority(cat, "repo", "flow"); !ok || got != want {
		t.Errorf("authority = %s, %t, want %s", got, ok, want)
	}
}
