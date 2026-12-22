package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/cli"
)

const operatingDoc = "../../docs/OPERATING.md"

func TestHelpAgentPrintsTheEmbeddedText(t *testing.T) {
	stdout, stderr := cliSuccess(t, "--state-dir", t.TempDir(), "help", "--agent")
	if stdout != agentHelp || stderr != "" {
		t.Fatalf("help --agent: stdout = %q, stderr = %q, want the embedded text", stdout, stderr)
	}
	if strings.Contains(stdout, "```") {
		t.Fatal("help --agent must be plain text, not Markdown")
	}
	for _, args := range [][]string{{"help"}, {"help", "--agents"}, {"help", "--agent", "extra"}} {
		requireCLIFailure(t, 2, cli.Usage("help"), append([]string{"--state-dir", t.TempDir()}, args...)...)
	}
}

func TestOperatorMCPSendsTheAgentHelp(t *testing.T) {
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "")
	stdin, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if _, err := stdin.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	previous := os.Stdin
	os.Stdin = stdin
	defer func() { os.Stdin = previous }()
	stdout, _ := cliSuccess(t, "--state-dir", t.TempDir(), "mcp")
	var resp struct {
		Result struct {
			Instructions string `json:"instructions"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(stdout), &resp); err != nil {
		t.Fatalf("bad initialize response %q: %v", stdout, err)
	}
	if resp.Result.Instructions != agentHelp {
		t.Fatalf("instructions = %q, want the text of help --agent", resp.Result.Instructions)
	}
}

func readOperatingDoc(t *testing.T) string {
	t.Helper()
	page, err := os.ReadFile(filepath.FromSlash(operatingDoc))
	if err != nil {
		t.Fatal(err)
	}
	return string(page)
}

func TestOperatingTextsStayShort(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		text string
		max  int
	}{
		{"docs/OPERATING.md", readOperatingDoc(t), 150},
		{"help --agent", agentHelp, 120},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if lines := strings.Count(tt.text, "\n"); lines == 0 || lines > tt.max {
				t.Fatalf("%s has %d lines, want 1 to %d", tt.name, lines, tt.max)
			}
		})
	}
}

var (
	codeSpan = regexp.MustCompile("`[^`\n]+`")
	flagName = regexp.MustCompile(`--[a-z][a-z-]*`)
)

// commandsIn returns what follows each "goworker " that text names as a
// command: in Markdown only fenced blocks and code spans count, in plain text
// every line does.
func commandsIn(text string, markdown bool) []string {
	code := text
	if markdown {
		var found []string
		fenced := false
		for line := range strings.SplitSeq(text, "\n") {
			switch {
			case strings.HasPrefix(line, "```"):
				fenced = !fenced
			case fenced && !strings.HasPrefix(strings.TrimSpace(line), "#"):
				found = append(found, line)
			case !fenced:
				for _, span := range codeSpan.FindAllString(line, -1) {
					found = append(found, strings.Trim(span, "`"))
				}
			}
		}
		code = strings.Join(found, "\n")
	}
	var commands []string
	for _, chunk := range strings.Split(code, "goworker ")[1:] {
		line, _, _ := strings.Cut(chunk, "\n")
		line, _, _ = strings.Cut(line, ";")
		line, _, _ = strings.Cut(line, ",")
		commands = append(commands, line)
	}
	return commands
}

func TestOperatingTextsNameRealCommands(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		text     string
		markdown bool
	}{
		{"docs/OPERATING.md", readOperatingDoc(t), true},
		{"help --agent", agentHelp, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			commands := commandsIn(tt.text, tt.markdown)
			if len(commands) < 10 {
				t.Fatalf("found only %d commands: %q", len(commands), commands)
			}
			for _, command := range commands {
				words := strings.Fields(command)
				if len(words) >= 2 && words[0] == "--state-dir" {
					words = words[2:]
				}
				if len(words) == 0 || words[0] == strings.ToUpper(words[0]) {
					continue // a placeholder such as COMMAND, not a command
				}
				usageLine := cli.Usage(words[0])
				if usageLine == cli.Usage("") {
					t.Errorf("%q: %s is not a goworker command", command, words[0])
					continue
				}
				for _, name := range flagName.FindAllString(command, -1) {
					if !strings.Contains(usageLine, name) {
						t.Errorf("%q: %s is not a flag of %s (%s)", command, name, words[0], usageLine)
					}
				}
			}
		})
	}
}
