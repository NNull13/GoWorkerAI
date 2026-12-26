package compare

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

const comparedConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"shop":{"root":"/shop","check":{"argv":["go","test","./..."]}}},
	"tools":[{"name":"notify","kind":"script","argv":["/bin/notify","--token","old-value"],"input_schema":{"type":"object"},"effect":true,"env":{"KEY":"secret:first"}}],
	"profiles":{"dev":{"adapter":"fake","access":"edit","tools":["notify"],"instructions":"Work."},"rev":{"adapter":"fake"}},
	"team":{"ana":{"profile":"dev","role":"builder","description":"Builds."},"boss":{"profile":"rev","role":"coordinator","description":"Leads."}},
	"workflows":{
		"fix":{"projects":["shop"],"inputs":{"issue":{"type":"string","max_bytes":100}},"rails":{"diff":{"max_lines":400}},"steps":[
			{"id":"build","type":"agent","profile":"dev","prompt":"Fix it."},
			{"id":"review","type":"agent","profile":"rev","prompt":"Look."},
			{"id":"ok","type":"approval","of":["build"]}]},
		"both":{"projects":["shop"],"steps":[{"id":"split","type":"parallel","branches":[
			{"name":"api","steps":[{"id":"one","type":"agent","profile":"rev"}]},
			{"name":"web","steps":[{"id":"two","type":"agent","profile":"rev"}]}]}]}},
	"triggers":{"daily":{"source":"schedule","project":"shop","cron":"0 9 * * *","target":{"workflow":"fix"}}}
}`

// inWords is a change in one line: where, what, and the values.
func inWords(c Change) string {
	place := strings.Join(slices.DeleteFunc([]string{c.Thing, c.Name, c.Workflow, c.Project, c.Within, c.Field}, func(s string) bool { return s == "" }), "|")
	line := fmt.Sprintf("%s %s: %s -> %s", c.Kind, place, string(c.Old), string(c.New))
	if c.Secret {
		line += " (secret)"
	}
	return line
}

func TestChanges(t *testing.T) {
	const branch = `{"name":"api","steps":[{"id":"one","type":"agent","profile":"rev"}]}`
	for _, tt := range []struct {
		name string
		// Pairs of old and new text.
		edits []string
		want  []string
	}{
		{"nothing", nil, nil},
		{"only the format", []string{`"max_bytes":100`, `"required":false, "max_bytes": 100`}, nil},
		{"project added", []string{`"projects":{"shop"`, `"projects":{"docs":{"root":"/docs"},"shop"`}, []string{`added project|docs:  -> {"root":"/docs"}`}},
		{"project check", []string{`"./..."]`, `"./cmd"]`}, []string{`changed project|shop|check.argv: ["go","test","./..."] -> ["go","test","./cmd"]`}},
		{"project limit", []string{`"root":"/shop"`, `"root":"/shop","max_parallel":2`}, []string{`added project|shop|max_parallel:  -> 2`}},
		{"profile access", []string{`"access":"edit"`, `"access":"edit_and_run"`}, []string{`changed profile|dev|access: "edit" -> "edit_and_run"`}},
		{"profile with another name", []string{`"rev":{"adapter":"fake"}`, `"eye":{"adapter":"fake"}`, `"profile":"rev"`, `"profile":"eye"`}, []string{
			`added profile|eye:  -> {"access":"read_only","adapter":"fake","isolation":"none","timeout":"30m0s"}`,
			`removed profile|rev: {"access":"read_only","adapter":"fake","isolation":"none","timeout":"30m0s"} -> `,
			`changed member|boss|profile: "rev" -> "eye"`,
			`changed step|one|both|branch api of step split|profile: "rev" -> "eye"`,
			`changed step|two|both|branch web of step split|profile: "rev" -> "eye"`,
			`changed step|review|fix|profile: "rev" -> "eye"`,
		}},
		{"member added", []string{`"team":{`, `"team":{"leo":{"profile":"rev","role":"reviewer","description":"Reviews."},`}, []string{
			`added member|leo:  -> {"description":"Reviews.","profile":"rev","role":"reviewer"}`}},
		{"tool removed", []string{`"tools":[{"name":"notify","kind":"script","argv":["/bin/notify","--token","old-value"],"input_schema":{"type":"object"},"effect":true,"env":{"KEY":"secret:first"}}],`, ``, `"tools":["notify"],`, ``}, []string{
			`removed tool|notify: {"argv":["/bin/notify","--token","(not shown)"],"effect":true,"env":{"KEY":"secret:first"},"input_schema":{"type":"object"},"kind":"script","name":"notify"} ->  (secret)`,
			`removed profile|dev|tools: ["notify"] -> `,
		}},
		{"secret argument", []string{`old-value`, `new-value`}, []string{`changed tool|notify|argv:  ->  (secret)`}},
		{"name of a secret", []string{`secret:first`, `secret:second`}, []string{`changed tool|notify|env.KEY: "secret:first" -> "secret:second"`}},
		{"key in a prompt", []string{`"Look."`, `"Use KNOWN-KEY."`}, []string{`changed step|review|fix|prompt: "Look." -> "(not shown)" (secret)`}},
		{"workflow input", []string{`"max_bytes":100`, `"max_bytes":200`}, []string{`changed workflow|fix|inputs.issue.max_bytes: 100 -> 200`}},
		{"workflow removed", []string{`"both":`, `"other":`}, []string{
			`added workflow|other:  -> {"projects":["shop"],"steps":[{"branches":[{"name":"api","steps":[{"id":"one","profile":"rev","type":"agent"}]},{"name":"web","steps":[{"id":"two","profile":"rev","type":"agent"}]}],"id":"split","type":"parallel"}]}`,
			`removed workflow|both: {"projects":["shop"],"steps":[{"branches":[{"name":"api","steps":[{"id":"one","profile":"rev","type":"agent"}]},{"name":"web","steps":[{"id":"two","profile":"rev","type":"agent"}]}],"id":"split","type":"parallel"}]} -> `,
		}},
		{"step prompt", []string{`"Fix it."`, `"Fix it well."`}, []string{`changed step|build|fix|prompt: "Fix it." -> "Fix it well."`}},
		{"step removed", []string{`{"id":"review","type":"agent","profile":"rev","prompt":"Look."},`, ``}, []string{
			`removed step|review|fix: {"id":"review","profile":"rev","prompt":"Look.","type":"agent"} -> `}},
		{"steps in another order", []string{
			`{"id":"build","type":"agent","profile":"dev","prompt":"Fix it."},`, ``, `"prompt":"Look."},`, `"prompt":"Look."},{"id":"build","type":"agent","profile":"dev","prompt":"Fix it."},`,
		}, []string{`changed workflow|fix|steps order: ["build","review","ok"] -> ["review","build","ok"]`}},
		{"step in a branch", []string{`{"id":"one",`, `{"id":"zero","type":"agent","profile":"rev"},{"id":"one",`}, []string{
			`added step|zero|both|branch api of step split:  -> {"id":"zero","profile":"rev","type":"agent"}`}},
		{"branch added", []string{branch, branch + `,{"name":"docs","steps":[{"id":"three","type":"agent","profile":"rev"}]}`}, []string{
			`added step|split|both|branches[docs]:  -> {"name":"docs","steps":[{"id":"three","profile":"rev","type":"agent"}]}`}},
		{"trigger", []string{`0 9 * * *`, `0 * * * *`}, []string{`changed trigger|daily|cron: "0 9 * * *" -> "0 * * * *"`}},
		{"trigger removed", []string{`"daily":{"source":"schedule","project":"shop","cron":"0 9 * * *","target":{"workflow":"fix"}}`, ``}, []string{
			`removed trigger|daily: {"catch_up":"skip","cron":"0 9 * * *","project":"shop","source":"schedule","target":{"workflow":"fix"},"timezone":"UTC"} -> `}},
		{"rule of a workflow", []string{`"max_lines":400`, `"max_lines":900`}, []string{`changed rule|diff.max_lines|fix: 400 -> 900`}},
		{"rule of a project", []string{`"root":"/shop"`, `"root":"/shop","rails":{"git":{"push":"allow"}}`}, []string{`added rule|git.push|shop:  -> "allow"`}},
		{"rules of all", []string{`"triggers"`, `"rails":{"budgets":{"tasks_per_day":5},"approval":{"timeout":"1h"}},"triggers"`}, []string{
			`added rule|approval.timeout:  -> "1h0m0s"`, `added rule|budgets.tasks_per_day:  -> 5`}},
		{"settings", []string{`"triggers"`, `"max_slots":3,"language":"es","triggers"`}, []string{`added setting|language:  -> "es"`, `added setting|max_slots:  -> 3`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			next := comparedConfig
			for i := 0; i < len(tt.edits); i += 2 {
				if !strings.Contains(next, tt.edits[i]) {
					t.Fatalf("%q is not in the configuration", tt.edits[i])
				}
				next = strings.ReplaceAll(next, tt.edits[i], tt.edits[i+1])
			}
			changes, err := Changes(normal(t, comparedConfig), normal(t, next), func(text string) bool { return strings.Contains(text, "KNOWN-KEY") })
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, change := range changes {
				got = append(got, inWords(change))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("changes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

func TestChangesFromNothing(t *testing.T) {
	changes, err := Changes(nil, normal(t, comparedConfig), func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, change := range changes {
		if change.Kind != Added || change.Old != nil || change.New == nil {
			t.Errorf("change = %s, want something new", inWords(change))
		}
		got = append(got, change.Thing+" "+change.Name)
	}
	want := []string{
		"tool notify", "project shop", "profile dev", "profile rev", "member ana", "member boss",
		"workflow both", "workflow fix", "trigger daily",
	}
	if !slices.Equal(got, want) {
		t.Errorf("changes = %q, want %q", got, want)
	}
}

// normal is the canonical form of a configuration, as the hub compares it.
func normal(t *testing.T, config string) []byte {
	t.Helper()
	data, err := manifest.Normalize([]byte(config), manifest.Adapters{{Name: "fake"}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}
