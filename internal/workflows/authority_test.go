package workflows

import (
	"reflect"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/skills"
)

func authorityFixture() Catalog {
	return Catalog{
		Projects:        map[string]Project{"repo": {Root: "/repo"}},
		ApprovalTimeout: time.Hour,
		Profiles:        map[string]Profile{"agent": {Adapter: "fake", Access: AccessReadOnly}},
		Workflows: map[string]Workflow{
			"flow": {Projects: []string{"repo"}, Steps: []Step{
				{ID: "agent", Kind: StepAgent, Profile: "agent"},
				{ID: "review", Kind: StepApproval, Of: []string{"agent"}},
			}},
		},
	}
}

func TestAuthorityCheckFormat(t *testing.T) {
	prior := authorityFixture()
	project := prior.Projects["repo"]
	project.Check = Command{Argv: []string{"go", "test", "./..."}, Timeout: time.Minute}
	prior.Projects["repo"] = project
	// This digest uses the canonical check encoding before Format was added.
	const want = "cc41ac3c429c82516ab92d98210c09295a26e39fd14c15103c51a34af5cc3ffd"
	if got, ok := Authority(prior, "repo", "flow"); !ok || got != want {
		t.Fatalf("authority with omitted format = %q, %t, want %s", got, ok, want)
	}

	next := authorityFixture()
	project.Check.Format = CheckFormatGoTest
	next.Projects["repo"] = project
	if got, want := AuthorityChanges(prior, next), []string{"project/repo", "workflow/flow/repo"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("AuthorityChanges = %v, want %v", got, want)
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
