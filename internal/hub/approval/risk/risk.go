// Package risk rates a change against the rails of a project.
package risk

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// maxFacts bounds the facts of a change.
	maxFacts = 16
	// MaxDetailBytes bounds the detail of a fact.
	MaxDetailBytes = 200
)

// builtinSecrets are the secret patterns the builtin entry stands for.
var builtinSecrets = []secretPattern{
	{"private key", regexp.MustCompile(`-{5}BEGIN [A-Z0-9 ]*PRIVATE KEY-{5}`)},
	{"AWS access key", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"GitHub token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})\b`)},
	{"Slack token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`)},
	{"API secret key", regexp.MustCompile(`\bsk-(ant-|proj-)?[A-Za-z0-9_-]{20,}`)},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
}

// dependencyManifests are files whose change alters what the project builds with.
var dependencyManifests = []string{
	"go.mod", "go.sum", "package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock",
	"Cargo.toml", "Cargo.lock", "requirements.txt", "pyproject.toml", "poetry.lock", "Gemfile", "Gemfile.lock",
}

// Facts rates a change against effective rails, the most serious facts first.
func Facts(rails workflows.Rails, change patch.Change) []workflows.RiskFact {
	// The bound holds for each level, so that no number of small facts leaves
	// out one that blocks the change.
	var levels [3][]workflows.RiskFact
	add := func(level, rule, detail string) {
		f := workflows.RiskFact{Level: level, Rule: rule, Detail: Clip(detail, MaxDetailBytes)}
		if same := &levels[riskRank(level)]; len(*same) < maxFacts && !slices.Contains(*same, f) {
			*same = append(*same, f)
		}
	}
	if len(change.Files) == 0 && !change.Unread {
		add(workflows.RiskElevated, "diff", "the change is empty")
	}
	if change.Unread {
		// Without a readable patch no rail can be checked.
		add(workflows.RiskRequire, "diff", "the change could not be read as a patch")
	}
	secrets := secretPatterns(rails.Secrets.Patterns)
	deleted := 0
	for _, f := range change.Files {
		if f.Deleted && !f.Moved {
			deleted++
		}
		if pattern, ok := firstMatch(rails.Paths.Deny, f.Path); ok {
			add(workflows.RiskBlock, "paths.deny", f.Path+" matches "+pattern)
		}
		for _, line := range f.Added {
			for _, s := range secrets {
				if s.pattern.MatchString(line) {
					add(workflows.RiskBlock, "secrets", s.name+" in "+f.Path)
				}
			}
		}
		if pattern, ok := firstMatch(rails.Paths.RequireApproval, f.Path); ok {
			add(workflows.RiskRequire, "paths.require_approval", f.Path+" matches "+pattern)
		}
		if !f.Deleted && slices.Contains(dependencyManifests, path.Base(f.Path)) {
			add(workflows.RiskElevated, "dependencies", f.Path)
		}
	}
	lines := change.Added + change.Removed
	if limit := rails.Diff.MaxLines; limit > 0 && lines > limit {
		add(workflows.RiskBlock, "diff.max_lines", fmt.Sprintf("%d changed lines, more than %d", lines, limit))
	}
	if limit := rails.Diff.MaxDeletedFiles; limit > 0 && deleted > limit {
		add(workflows.RiskBlock, "diff.max_deleted_files", fmt.Sprintf("%d deleted files, more than %d", deleted, limit))
	}
	if limit := rails.Diff.RequireApprovalOverLines; limit > 0 && lines > limit {
		add(workflows.RiskRequire, "diff.require_approval_over_lines", fmt.Sprintf("%d changed lines, more than %d", lines, limit))
	}
	facts := slices.Concat(levels[:]...)
	return facts[:min(len(facts), maxFacts)]
}

// AllDenied reports whether every file of a change is on a denied path, so that
// nothing of the work is left without them.
func AllDenied(rails workflows.Rails, change patch.Change) bool {
	return len(change.Files) > 0 && !slices.ContainsFunc(change.Files, func(f patch.File) bool {
		_, denied := firstMatch(rails.Paths.Deny, f.Path)
		return !denied
	})
}

func riskRank(level string) int {
	return slices.Index([]string{workflows.RiskBlock, workflows.RiskRequire, workflows.RiskElevated}, level)
}

type secretPattern struct {
	name    string
	pattern *regexp.Regexp
}

// secretPatterns expands builtin and compiles the configured expressions,
// which validation has already checked.
func secretPatterns(configured []string) []secretPattern {
	var out []secretPattern
	for _, p := range configured {
		if p == workflows.SecretsBuiltin {
			out = append(out, builtinSecrets...)
			continue
		}
		if re, err := regexp.Compile(p); err == nil {
			out = append(out, secretPattern{"secret pattern " + strconv.Quote(p), re})
		}
	}
	return out
}

func firstMatch(patterns []string, name string) (string, bool) {
	for _, p := range patterns {
		if matchPath(p, name) {
			return p, true
		}
	}
	return "", false
}

// matchPath matches a repository path against a rails pattern. "**" stands
// for any number of directories; other segments use path.Match. A pattern
// without "/" matches the file name at any depth, as in .gitignore.
func matchPath(pattern, name string) bool {
	if !strings.Contains(pattern, "/") {
		ok, _ := path.Match(pattern, path.Base(name))
		return ok
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for i := 0; i <= len(name); i++ {
				if matchSegments(pattern[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, _ := path.Match(pattern[0], name[0]); !ok {
			return false
		}
		pattern, name = pattern[1:], name[1:]
	}
	return len(name) == 0
}

// Confined reports whether the steps before a gate used only local work
// with no network, effect tools or workflow sends, and every changed path
// lies within the paths declared by the editing steps. A touch ending in "/"
// covers its descendants.
func Confined(cfg workflows.Catalog, steps []workflows.Step, inputs json.RawMessage, change patch.Change) bool {
	if change.Unread {
		return false
	}
	effects := map[string]bool{}
	for _, tool := range cfg.Tools {
		effects[tool.Name] = tool.Acts()
	}
	var touches []string
	for _, step := range steps {
		if step.Kind == workflows.StepParallel || step.Kind == workflows.StepWorkflow || step.Kind == workflows.StepAction || (step.Kind == workflows.StepTool && effects[step.Tool]) {
			return false
		}
		if step.Kind != workflows.StepAgent {
			continue
		}
		profiles := cfg.StepProfiles(step)
		editor := false
		for _, name := range profiles {
			profile := cfg.Profiles[name]
			if profile.Network || slices.ContainsFunc(profile.Tools, func(grant string) bool {
				tool, _, _ := strings.Cut(grant, ".")
				return effects[grant] || effects[tool]
			}) {
				return false
			}
			editor = editor || workflows.CanEdit(profile.Access)
		}
		if !editor {
			continue
		}
		declared := step.Context.ResolveTouches(inputs)
		if len(declared) == 0 {
			return false
		}
		touches = append(touches, declared...)
	}
	for _, name := range change.Paths() {
		if !slices.ContainsFunc(touches, func(touch string) bool {
			return name == touch || (strings.HasSuffix(touch, "/") && strings.HasPrefix(name, touch))
		}) {
			return false
		}
	}
	return true
}

// DeniedTouch returns the first path that an editing agent step of a workflow
// declares for the inputs and that a deny pattern of the effective rails matches.
func DeniedTouch(cat workflows.Catalog, workflow, project string, inputs json.RawMessage) (touch, pattern string, denied bool) {
	rails := workflows.EffectiveRails(cat, project, workflow)
	flow, _ := cat.FindWorkflow(workflow)
	for _, step := range flow.AllSteps() {
		if step.Kind != workflows.StepAgent || !slices.ContainsFunc(cat.StepProfiles(step), func(name string) bool {
			return workflows.CanEdit(cat.Profiles[name].Access)
		}) {
			continue
		}
		for _, declared := range step.Context.ResolveTouches(inputs) {
			if pattern, ok := firstMatch(rails.Paths.Deny, strings.TrimSuffix(declared, "/")); ok {
				return declared, pattern, true
			}
		}
	}
	return "", "", false
}

// Clip cuts text to limit bytes without leaving half a character, and marks the
// cut.
func Clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	const mark = "…"
	if limit < len(mark) {
		return strings.ToValidUTF8(text[:limit], "")
	}
	return strings.ToValidUTF8(text[:limit-len(mark)], "") + mark
}

// HoldsSecret reports whether text has a secret of a kind that the builtin
// patterns know.
func HoldsSecret(text string) bool {
	return slices.ContainsFunc(builtinSecrets, func(s secretPattern) bool { return s.pattern.MatchString(text) })
}

// RedactSecrets masks the spans matched by the builtin secret patterns.
func RedactSecrets(text, replacement string) string {
	for _, secret := range builtinSecrets {
		text = secret.pattern.ReplaceAllLiteralString(text, replacement)
	}
	return text
}
