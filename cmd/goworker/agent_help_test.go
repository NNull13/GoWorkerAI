package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client/guide"
	"github.com/NNull13/GoWorkerAI/v2/internal/agentmcp"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli"
	"github.com/NNull13/GoWorkerAI/v2/internal/eval"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

const (
	operatingDoc = "../../docs/OPERATING.md"
	readmeDoc    = "../../README.md"
)

func TestHelpAgentPrintsTheEmbeddedText(t *testing.T) {
	stdout, stderr := cliSuccess(t, "--state-dir", t.TempDir(), "help", "--agent")
	if stdout != agentHelp || stderr != "" {
		t.Fatalf("help --agent: stdout = %q, stderr = %q, want the embedded text", stdout, stderr)
	}
	if strings.Contains(stdout, "```") {
		t.Fatal("help --agent must be plain text, not Markdown")
	}
	for _, args := range [][]string{{"help", "--agents"}, {"help", "--agent", "extra"}} {
		requireCLIFailure(t, 2, cli.Usage("help"), append([]string{"--state-dir", t.TempDir()}, args...)...)
	}
}

// The packages behind two commands print their own usage line, and the CLI may
// not import them to share it.
func TestUsageLinesAgree(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]string{"agent": agentmcp.Usage, "eval": eval.Usage} {
		if got := cli.Usage(command); got != want {
			t.Errorf("usage of %s = %q in the CLI and %q in its package", command, got, want)
		}
	}
}

func TestGuideKnowsTheComputer(t *testing.T) {
	dir := t.TempDir()
	stdout, stderr := cliSuccess(t, "--state-dir", dir, "guide")
	if stderr != "" || !strings.HasPrefix(stdout, "# GoWorkerAI") || !strings.Contains(stdout, "--state-dir "+dir+" status") || !strings.Contains(stdout, "GoWorkerAI is installed") {
		t.Fatalf("guide: stdout = %q, stderr = %q", stdout, stderr)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("guide wrote in the state directory: %v, %v", entries, err)
	}
}

func TestOperatorMCPSendsTheAgentHelp(t *testing.T) {
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "")
	feedStdin(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`+"\n")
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

func readDoc(t *testing.T, path string) string {
	t.Helper()
	page, err := os.ReadFile(filepath.FromSlash(path))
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
		{"docs/OPERATING.md", readDoc(t, operatingDoc), 150},
		{"help --agent", agentHelp, 120},
		{"the guide", guide.Text(guide.Install{}), 270},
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
	// invocation matches goworker where a shell would run it, not where it is
	// an argument, such as a container name.
	invocation  = regexp.MustCompile(`(?m)(?:^|[|&(] *|-- |goworker |[A-Z]=\S+ )goworker +(.+)$`)
	commandName = regexp.MustCompile(`^[a-z][a-z-]*$`)
)

// commandsIn returns what follows each "goworker " that text runs: in Markdown
// in fenced blocks and code spans, in plain text on every line that names it.
func commandsIn(text string, markdown bool) []string {
	var lines []string
	if markdown {
		fenced := false
		for line := range strings.SplitSeq(text, "\n") {
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "```"):
				fenced = !fenced
			case fenced && !strings.HasPrefix(line, "#"):
				lines = append(lines, line)
			case !fenced:
				for _, span := range codeSpan.FindAllString(line, -1) {
					lines = append(lines, strings.Trim(span, "`"))
				}
			}
		}
		text = strings.Join(lines, "\n")
		lines = nil
		for _, found := range invocation.FindAllStringSubmatch(text, -1) {
			lines = append(lines, found[1])
		}
	} else {
		for _, chunk := range strings.Split(text, "goworker ")[1:] {
			line, _, _ := strings.Cut(chunk, "\n")
			lines = append(lines, line)
		}
	}
	for i, line := range lines {
		line, _, _ = strings.Cut(line, ";")
		lines[i], _, _ = strings.Cut(line, ",")
	}
	return lines
}

func TestOperatingTextsNameRealCommands(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		text     string
		markdown bool
		wantMin  int
	}{
		{"docs/OPERATING.md", readDoc(t, operatingDoc), true, 10},
		{"help --agent", agentHelp, false, 10},
		{"the guide", guide.Text(guide.Install{}), true, 50},
		{"README.md", readDoc(t, readmeDoc), true, 15},
		{"desktop/README.md", readDoc(t, "../../desktop/README.md"), true, 1},
		{"examples/README.md", readDoc(t, "../../examples/README.md"), true, 4},
		{"docs/AGENT_CLI.md", readDoc(t, "../../docs/AGENT_CLI.md"), true, 10},
		{"docs/API.md", readDoc(t, "../../docs/API.md"), true, 5},
		{"docs/ARCHITECTURE.md", readDoc(t, "../../docs/ARCHITECTURE.md"), true, 1},
		{"docs/CONFIGURATION.md", readDoc(t, "../../docs/CONFIGURATION.md"), true, 30},
		{"docs/DOCKER.md", readDoc(t, "../../docs/DOCKER.md"), true, 5},
		{"docs/EVALS.md", readDoc(t, "../../docs/EVALS.md"), true, 3},
		{"docs/KUBERNETES.md", readDoc(t, "../../docs/KUBERNETES.md"), true, 4},
		{"docs/REMOTE.md", readDoc(t, "../../docs/REMOTE.md"), true, 8},
		{"docs/SECURITY.md", readDoc(t, "../../docs/SECURITY.md"), true, 5},
		{"docs/SERVICE.md", readDoc(t, "../../docs/SERVICE.md"), true, 10},
		{"docs/STATE.md", readDoc(t, "../../docs/STATE.md"), true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			commands := commandsIn(tt.text, tt.markdown)
			if len(commands) < tt.wantMin {
				t.Fatalf("found only %d commands: %q", len(commands), commands)
			}
			for _, command := range commands {
				words := strings.Fields(command)
				if len(words) >= 2 && words[0] == "--state-dir" {
					words = words[2:]
				}
				if len(words) == 0 || !commandName.MatchString(words[0]) {
					continue // a placeholder such as COMMAND, or a permission pattern
				}
				usageLine := cli.Usage(words[0])
				if usageLine == cli.Usage("") {
					t.Errorf("%q: %s is not a goworker command", command, words[0])
					continue
				}
				_, arguments, _ := strings.Cut(usageLine, words[0]+" ")
				if len(words) > 1 && commandName.MatchString(words[1]) && commandName.MatchString(arguments[:min(1, len(arguments))]) &&
					!regexp.MustCompile(`\b`+words[1]+`\b`).MatchString(arguments) {
					t.Errorf("%q: %s is not a subcommand of %s (%s)", command, words[1], words[0], usageLine)
				}
				for _, name := range flagName.FindAllString(strings.Join(words, " "), -1) {
					if !strings.Contains(usageLine, name) {
						t.Errorf("%q: %s is not a flag of %s (%s)", command, name, words[0], usageLine)
					}
				}
			}
		})
	}
}

// A complete manifest in the docs must validate as a reader would paste it.
func TestDocManifestsValidate(t *testing.T) {
	t.Parallel()
	page := readDoc(t, "../../docs/CONFIGURATION.md")
	found := 0
	for _, block := range strings.Split(page, "```yaml\n")[1:] {
		source, _, _ := strings.Cut(block, "```")
		if !strings.HasPrefix(source, "apiVersion:") {
			continue
		}
		found++
		path := filepath.Join(t.TempDir(), "goworker.yaml")
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := manifest.Load(path, manifestAdapters()); err != nil {
			t.Errorf("manifest %d of docs/CONFIGURATION.md: %v\n%s", found, err, source)
		}
	}
	if found < 2 {
		t.Fatalf("found only %d complete manifests", found)
	}
}

func TestOverviewHelp(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		stdout, stderr := cliSuccess(t, append([]string{"--state-dir", dir}, args...)...)
		if stdout != cli.Help || stderr != "" {
			t.Errorf("%q: stdout = %q, stderr = %q, want the overview on stdout", args, stdout, stderr)
		}
	}
	requireCLIFailure(t, 2, cli.Welcome(), "--state-dir", dir)
}
