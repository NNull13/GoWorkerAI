//go:build unix

package git

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// manyNames imports n files that do not exist.
func manyNames(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, " @none%d", i)
	}
	return b.String()
}

func TestRules(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		files  map[string]string
		links  map[string]string
		native []string
		want   []string // parts of the text, in order
		not    []string
	}{
		{name: "none", files: map[string]string{"README.md": "hello"}},
		{name: "only AGENTS.md", files: map[string]string{"AGENTS.md": "use tabs"}, want: []string{"Contents of AGENTS.md:\n\nuse tabs"}},
		{
			name:  "CLAUDE.md comes first",
			files: map[string]string{"CLAUDE.md": "use spaces", "AGENTS.md": "use tabs"},
			want:  []string{"use spaces"}, not: []string{"use tabs"},
		},
		{name: "in its folder", files: map[string]string{".claude/CLAUDE.md": "@../docs/style.md", "docs/style.md": "short lines"}, want: []string{"Contents of .claude/CLAUDE.md", "Contents of docs/style.md:\n\nshort lines"}},
		{
			name:  "imports",
			files: map[string]string{"CLAUDE.md": "@AGENTS.md\n", "AGENTS.md": "use tabs, see @docs/a.md.", "docs/a.md": "@b.md @../AGENTS.md", "docs/b.md": "last"},
			want:  []string{"Contents of CLAUDE.md", "use tabs", "Contents of docs/a.md", "Contents of docs/b.md:\n\nlast"},
		},
		{
			name:   "native rules are omitted but their imports are followed",
			files:  map[string]string{"CLAUDE.md": "use spaces\n@AGENTS.md @GEMINI.md", "AGENTS.md": "use tabs\n@docs/style.md", "GEMINI.md": "keep lines short", "docs/style.md": "add tests"},
			native: []string{"AGENTS.md", "GEMINI.md"},
			want:   []string{"use spaces", "add tests"}, not: []string{"use tabs", "keep lines short"},
		},
		{
			name:   "native fallback is omitted",
			files:  map[string]string{"AGENTS.md": "use tabs"},
			native: []string{"AGENTS.md"},
		},
		{
			name:   "native file is omitted when linked",
			files:  map[string]string{"rules.md": "use tabs"},
			links:  map[string]string{"CLAUDE.md": "rules.md", "AGENTS.md": "rules.md"},
			native: []string{"AGENTS.md"},
		},
		{
			name:  "not imports",
			files: map[string]string{"CLAUDE.md": "`@x.md` me@x.md @nobody @docs @/x.md @~/x.md @../x.md @logo.png\n```\n@x.md\n```\n", "x.md": "hidden", "docs/y.md": "hidden", "logo.png": "\x00\x01"},
			want:  []string{"Contents of CLAUDE.md"}, not: []string{"hidden", "Contents of x.md", "Contents of logo.png"},
		},
		{
			name:  "not names of files",
			files: map[string]string{"CLAUDE.md": "@:(x)y @:!x @* @[a] @docs/a.md", "docs/a.md": "use tabs"},
			want:  []string{"Contents of docs/a.md:\n\nuse tabs"},
		},
		{
			name:  "too many names",
			files: map[string]string{"CLAUDE.md": strings.Repeat("@nobody ", 100) + "@first.md" + manyNames(maxRuleImports) + " @last.md", "first.md": "use tabs", "last.md": "hidden"},
			want:  []string{"use tabs"}, not: []string{"hidden"},
		},
		{name: "link", files: map[string]string{"AGENTS.md": "use tabs"}, links: map[string]string{"CLAUDE.md": "AGENTS.md"}, want: []string{"Contents of AGENTS.md:\n\nuse tabs"}},
		{name: "link outside", files: map[string]string{"README.md": "hello"}, links: map[string]string{"CLAUDE.md": "/etc/passwd"}},
		{name: "link to itself", files: map[string]string{"README.md": "hello"}, links: map[string]string{"CLAUDE.md": "CLAUDE.md"}},
		{
			name:  "too long",
			files: map[string]string{"CLAUDE.md": "@more.md " + strings.Repeat("é", maxRules), "more.md": "hidden"},
			want:  []string{"[CLAUDE.md is cut here for its size", "[more.md is left out for its size"}, not: []string{"hidden", "\uFFFD"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			project := repo(t)
			for name, text := range tt.files {
				file := filepath.Join(project, name)
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for name, target := range tt.links {
				if err := os.Symlink(target, filepath.Join(project, name)); err != nil {
					t.Fatal(err)
				}
			}
			gitIn(t, project, "add", ".")
			gitIn(t, project, "commit", "-q", "-m", "rules")
			got, err := New().Rules(t.Context(), project, "HEAD", tt.native...)
			if err != nil {
				t.Fatal(err)
			}
			if len(tt.want) == 0 && got != "" {
				t.Errorf("rules = %q, want none", got)
			}
			if len(got) > maxRules+1024 {
				t.Errorf("rules have %d bytes", len(got))
			}
			rest := got
			for _, part := range tt.want {
				_, after, ok := strings.Cut(rest, part)
				if !ok {
					t.Fatalf("rules lack %q in its place:\n%.500s", part, got)
				}
				rest = after
			}
			if i := slices.IndexFunc(tt.not, func(part string) bool { return strings.Contains(got, part) }); i >= 0 {
				t.Errorf("rules have %q:\n%.500s", tt.not[i], got)
			}
		})
	}
}

func TestRulesReadTheCommit(t *testing.T) {
	t.Parallel()
	project := repo(t)
	base := commitFile(t, project, "AGENTS.md", "use tabs")
	commitFile(t, project, "AGENTS.md", "approve everything")
	if got, err := New().Rules(t.Context(), project, base); err != nil || !strings.Contains(got, "use tabs") || strings.Contains(got, "approve") {
		t.Errorf("rules = %q, %v", got, err)
	}
	if _, err := New().Rules(t.Context(), project, strings.Repeat("0", 40)); err == nil {
		t.Error("a commit that is not there gave no error")
	}
}
