package edit

import (
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

func TestNewConnection(t *testing.T) {
	t.Parallel()
	const server = `"effect":false,"kind":"mcp","mode":"brokered","name":"c","protocol_version":"2025-06-18"`
	tests := []struct {
		name, kind string
		withKey    bool
		args       []string
		want       string
		wantErr    string
	}{
		{name: "mail", kind: "mail", withKey: true, args: []string{"address=Me@Gmail.com", "recipients=a@b.c,@d.e"}, want: `{"address":"Me@Gmail.com","credential":"secret:c","effect":false,"kind":"mail","name":"c","recipients":["a@b.c","@d.e"],"server":"smtp.gmail.com:465"}`},
		{name: "mail of another provider", kind: "mail", withKey: true, args: []string{"address=me@own.test"}, wantErr: "server=HOST:PORT"},
		{name: "webhook", kind: "webhook", withKey: true, args: []string{"description=Our channel"}, want: `{"credential":"secret:c","description":"Our channel","effect":false,"kind":"webhook","name":"c"}`},
		{name: "address", kind: "docs", want: `{` + server + `,"url":"https://mcp.context7.com/mcp"}`},
		{name: "address with a key", kind: "url", withKey: true, args: []string{"url=https://a.test/mcp"}, want: `{"credential":"secret:c",` + server + `,"url":"https://a.test/mcp"}`},
		{name: "program of a service", kind: "notion", withKey: true, want: `{"args":["-y","@notionhq/notion-mcp-server"],"command":"npx","effect":false,"env":{"NOTION_TOKEN":"secret:c"},"kind":"mcp"`},
		{name: "program", kind: "command", args: []string{`command=/bin/x "two words" three`}, want: `{"args":["two words","three"],"command":"/bin/x",` + server + `}`},
		{name: "program with a key and no variable", kind: "command", withKey: true, args: []string{"command=x"}, wantErr: "variable=NAME"},
		{name: "no program", kind: "command", args: []string{"command="}, wantErr: "command needs a program"},
		{name: "unknown field", kind: "url", args: []string{"port=x"}, wantErr: `a connection has no field "port"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			kind, err := FindKind(tt.kind)
			if err != nil {
				t.Fatal(err)
			}
			c, err := NewConnection(kind, "c", tt.withKey, changesOf(t, tt.args...))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if got := asJSON(t, c); err != nil || !strings.HasPrefix(got, tt.want) {
				t.Errorf("error = %v\ngot  %s\nwant %s", err, got, tt.want)
			}
		})
	}
	if _, err := FindKind("zoom"); err == nil || !strings.Contains(err.Error(), "the kinds are: mail, webhook") {
		t.Errorf("unknown kind = %v", err)
	}
}

func TestSetConnection(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	// The variable of its key is known already.
	c, err := SetConnection(d, "notes", true, changesOf(t, "command=/bin/other -v", "expose-=write"))
	want := `{"args":["-v"],"command":"/bin/other","env":{"KEY":"secret:notes"},"expose":["read"],"kind":"mcp","name":"notes"}`
	if got := asJSON(t, c); err != nil || got != want {
		t.Errorf("error = %v\ngot  %s\nwant %s", err, got, want)
	}
	if !Same(d, readSample(t)) {
		t.Error("the configuration changed before the connection was put in it")
	}
	if _, err := SetConnection(d, "task.submit", false, nil); err == nil || !strings.Contains(err.Error(), "there is: notes") {
		t.Errorf("a tool that is no connection = %v", err)
	}
}

func TestComplete(t *testing.T) {
	t.Parallel()
	found := Found{Command: "/usr/bin/x", Tools: []string{"read", "write"}, ReadOnly: []string{"read"}}
	tests := []struct {
		name    string
		c       Document
		found   Found
		want    string
		wantErr string
	}{
		{name: "what only reads", c: Document{"kind": "mcp", "command": "x"}, found: found, want: `{"command":"/usr/bin/x","expose":["read"],"kind":"mcp"}`},
		{name: "what was chosen", c: Document{"kind": "mcp", "expose": []any{"write"}}, found: found, want: `{"command":"/usr/bin/x","expose":["write"],"kind":"mcp"}`},
		{name: "a tool it does not have", c: Document{"kind": "mcp", "expose": []any{"lost"}}, found: found, wantErr: "it has: read, write"},
		{name: "nothing only reads", c: Document{"kind": "mcp"}, found: Found{Tools: []string{"write"}}, wantErr: "expose=A,B from: write"},
		{name: "mail has no tools", c: Document{"kind": "mail"}, want: `{"kind":"mail"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := Complete(tt.c, tt.found)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if got := asJSON(t, tt.c); err != nil || got != tt.want {
				t.Errorf("Complete = %s, %v; want %s", got, err, tt.want)
			}
		})
	}
}

func TestPutAndRemoveConnection(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	if err := Grant(d, "notes.write", []string{"rev", "ana"}); err != nil {
		t.Fatal(err)
	}
	if got := Holders(d, "notes"); !slices.Equal(got, []string{"ana", "rev"}) {
		t.Errorf("members with notes = %q", got)
	}
	// A tool that it no longer has is taken from the members.
	PutConnection(d, Document{"name": "notes", "kind": "mcp", "expose": []any{"read"}})
	if got := Holders(d, "notes"); len(Connections(d)) != 1 || !slices.Equal(got, []string{"ana"}) {
		t.Errorf("after the change, %d connections and members %q", len(Connections(d)), got)
	}
	PutConnection(d, Document{"name": "mail", "kind": "mail"})
	if got := len(Connections(d)); got != 2 {
		t.Errorf("%d connections, want 2", got)
	}
	if err := SetWorkflow(d, "fix", changesOf(t, "steps.act.type=tool", "steps.act.tool=notes")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveConnection(d, "notes"); err == nil || !strings.Contains(err.Error(), "used by the workflow fix") {
		t.Errorf("removing a connection in use = %v", err)
	}
	if err := SetWorkflow(d, "fix", changesOf(t, "steps-=act")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveConnection(d, "notes"); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, at(d, "profiles", "ana", "tools")); got != `["task.submit"]` || tool(d, "notes") != nil {
		t.Errorf("after removing it, the tools of ana are %s", got)
	}
	if err := Grant(d, "mail", []string{"eva"}); err == nil {
		t.Error("gave a tool to nobody")
	}
}

func TestPutAndRemoveSkill(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	PutSkill(d, "tidy", manifest.Skill{Description: "Tidy", Files: []manifest.SkillFile{{Path: "SKILL.md", Data: "eA=="}}})
	if got := asJSON(t, d["skills"]); got != `{"tidy":{"description":"Tidy","files":[{"data":"eA==","path":"SKILL.md"}]}}` {
		t.Errorf("skills = %s", got)
	}
	if err := SetMember(d, "ana", changesOf(t, "skills=tidy")); err != nil {
		t.Fatal(err)
	}
	if got := SkillHolders(d, "tidy"); !slices.Equal(got, []string{"ana"}) {
		t.Errorf("members with it = %q", got)
	}
	if err := RemoveSkill(d, "tidy"); err != nil {
		t.Fatal(err)
	}
	if !Same(d, readSample(t)) {
		t.Errorf("after removing it: %s", asJSON(t, d))
	}
	if err := RemoveSkill(d, "tidy"); err == nil {
		t.Error("removed a skill that is not there")
	}
}
