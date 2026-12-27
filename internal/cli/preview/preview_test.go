package preview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const previewBody = `{"active":"rev1","authority":["profile/dev","workflow/fix/shop"],"stops":["t_0007"],"changes":[
	{"kind":"changed","thing":"profile","name":"dev","field":"access","old":"edit","new":"edit_and_run","permission":true},
	{"kind":"changed","thing":"step","name":"build","workflow":"fix","field":"prompt","old":"Fix it.","new":"Fix it well.","permission":false}]}`

func TestChangeLine(t *testing.T) {
	long := strings.Repeat("a", 200)
	for _, tt := range []struct {
		name   string
		change client.ConfigChange
		want   string
	}{
		{"field", client.ConfigChange{Kind: "changed", Thing: "profile", Name: "dev", Field: "network", Old: raw(`false`), New: raw(`true`)}, "profile dev, network: no -> yes"},
		{"field not there before", client.ConfigChange{Kind: "added", Thing: "profile", Name: "dev", Field: "tools", New: raw(`["a","b c"]`)}, `profile dev, tools: not set -> [a, "b c"]`},
		{"thing added", client.ConfigChange{Kind: "added", Thing: "member", Name: "ana", New: raw(`{"role":"builder","description":"Builds well."}`)}, `added member ana: description "Builds well.", role builder`},
		{"workflow added", client.ConfigChange{Kind: "added", Thing: "workflow", Name: "fix", New: raw(`{"projects":["shop"],"steps":[{"id":"a","type":"check"},{"id":"b"}]}`)}, `added workflow fix: projects [shop], steps [a, b]`},
		{"thing removed", client.ConfigChange{Kind: "removed", Thing: "step", Name: "one", Workflow: "fix", Within: "branch api of step split", Old: raw(`{"id":"one"}`)}, "removed step one in branch api of step split of workflow fix"},
		{"rule", client.ConfigChange{Kind: "added", Thing: "rule", Name: "diff.max_lines", Project: "shop", New: raw(`400`)}, "rule diff.max_lines of project shop: not set -> 400"},
		{"only a secret", client.ConfigChange{Kind: "changed", Thing: "tool", Name: "notify", Field: "argv", Secret: true}, "tool notify, argv: changed, but it has a secret, so its value is not shown"},
		{"long text", client.ConfigChange{Kind: "changed", Thing: "step", Name: "b", Workflow: "fix", Field: "prompt", Old: raw(`"` + long + `x` + long + `"`), New: raw(`"` + long + `yy` + long + `"`)},
			`step b of workflow fix, prompt: "…` + long[:20] + `x` + long[:20] + `…" -> "…` + long[:20] + `yy` + long[:20] + `…"`},
		{"long list", client.ConfigChange{Kind: "changed", Thing: "tool", Name: "t", Field: "recipients", Old: raw(`["` + long + `","b"]`), New: raw(`["` + long + `","c"]`)}, "tool t, recipients: now without [b] and with [c]"},
		{"what a terminal obeys", client.ConfigChange{Kind: "changed", Thing: "tool", Name: "t", Field: "url", Old: raw(`"a"`), New: raw(`"\u001b[2Jb"`)}, `tool t, url: a -> "\x1b[2Jb"`},
		{"very long value", client.ConfigChange{Kind: "added", Thing: "setting", Name: "language", New: raw(`"` + long + `"`)}, "setting language: not set -> " + long[:120] + "… (80 more characters)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := changeLine(tt.change); got != tt.want {
				t.Errorf("line = %q\nwant   %q", got, tt.want)
			}
		})
	}
}

func raw(text string) json.RawMessage { return json.RawMessage(text) }

func TestText(t *testing.T) {
	const profile = `{"kind":"changed","thing":"profile","name":"dev","field":"access","old":"edit","new":"read_only","permission":true}`
	for _, tt := range []struct {
		name, body string
		repin      bool
		want       string
	}{
		{"nothing", `{"active":"rev1"}`, false, "Nothing changes: the active configuration rev1 is the same.\n"},
		{"all of it", previewBody, false, `Changes compared with the active configuration rev1:

Permissions and rules
  profile dev, access: edit -> edit_and_run
  workflows affected: fix (on shop)

Everything else
  step build of workflow fix, prompt: "Fix it." -> "Fix it well."

These unfinished tasks stop before their next changed step: t_0007
To take them along, publish with --repin. Or move one later with goworker repin TASK.
`},
		{"with a repin", `{"active":"rev1","stops":["t_0007","t_0009"],"changes":[` + profile + `]}`, true, `Changes compared with the active configuration rev1:

Permissions and rules
  profile dev, access: edit -> read_only

These unfinished tasks go on with the new configuration (--repin): t_0007, t_0009
`},
		{"first one", `{"active":"none","changes":[{"kind":"added","thing":"setting","name":"language","new":"es"}]}`, false, `No configuration is active yet, so all of this is new.

Everything else
  setting language: not set -> es
`},
		{"authority without a change of its own", `{"active":"rev1","authority":["profile/rev"],"changes":[` + profile + `]}`, false, `Changes compared with the active configuration rev1:

Permissions and rules
  profile dev, access: edit -> read_only
  profile rev: its agent tool or what it may do
`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var preview client.ConfigPreview
			if err := json.Unmarshal([]byte(tt.body), &preview); err != nil {
				t.Fatal(err)
			}
			if got := Text(preview, tt.repin); got != tt.want {
				t.Errorf("text:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}
