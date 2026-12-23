package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Bounds of the risk report kept in an approval subject and its event.
const (
	maxRiskFacts       = 16
	maxRiskDetailBytes = 200
	maxRiskEventBytes  = 4 << 10
)

// riskReport is the gate's assessment of a change. It is stored in the
// approval subject, so a person sees why the gate asks for them, and in the
// approval_auto event of an automatic decision.
type riskReport struct {
	Policy string `json:"policy"`
	workflows.RiskDecision
	Facts []workflows.RiskFact `json:"facts,omitempty"`
	Judge *workflows.Judgement `json:"judge,omitempty"`
}

// blocked reports whether a rail blocks the change.
func (r riskReport) blocked() bool {
	return slices.ContainsFunc(r.Facts, func(f workflows.RiskFact) bool { return f.Level == workflows.RiskBlock })
}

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

// assessRisk gathers the facts of the reviewed change and decides the gate
// at position index. revisions counts the changes already requested there.
func (h *Hub) assessRisk(ctx context.Context, task tasks.Task, cfg workflows.Catalog, workflow workflows.Workflow, index int, diff []byte, snapshot string, observed executionEvidence, revisions int) riskReport {
	gate := workflow.Steps[index]
	policy, rails := h.strictestGate(ctx, task, cfg, gate)
	report := riskReport{Policy: policy}
	change := parsePatch(diff)
	report.Facts = railFacts(rails, change)
	in := workflows.RiskInput{Policy: report.Policy, Facts: report.Facts}
	if judgement := judgementFor(gate, observed); judgement != nil {
		judgement.RiskReasons = clip(judgement.RiskReasons, maxRiskDetailBytes)
		report.Judge, in.Judge = judgement, judgement
	}
	for i := index - 1; i >= 0; i-- {
		if step := workflow.Steps[i]; step.Kind == workflows.StepCheck && workflow.Route(i, observed.taken) == workflows.RouteRuns {
			e, ok := observed.latest[step.ID]
			in.CheckPassed = ok && e.Snapshot == snapshot
			break
		}
	}
	var ran []workflows.Step
	for i, step := range workflow.Steps[:index] {
		if workflow.Route(i, observed.taken) == workflows.RouteRuns {
			ran = append(ran, step)
		}
	}
	in.Confined = confined(cfg, ran, task.Inputs, change)
	_, revisable := workflow.RevisedStep(index, observed.taken)
	in.CanRevise = revisable && revisions < gate.RevisionLimit()
	report.RiskDecision = workflows.DecideRisk(in)
	if report.Outcome != workflows.GateHuman && h.autonomyPaused(ctx) {
		report.Outcome = workflows.GateHuman
		report.Because(workflows.CodeAutonomyPaused, "autonomy is paused")
	}
	return report
}

// judgementFor returns what the gate's judge says. Without a judge, a reviewed
// step that objects still counts, so an undeclared reviewer can stop an
// automatic approval but never grant one.
func judgementFor(gate workflows.Step, observed executionEvidence) *workflows.Judgement {
	if gate.Judge != "" {
		judgement := workflows.Judgement{}
		if e, ok := observed.latest[gate.Judge]; ok && e.Handoff {
			judgement = workflows.ReadJudgement(e.Output)
		}
		return &judgement
	}
	for _, id := range gate.Of {
		e, ok := observed.latest[id]
		if !ok || !e.Handoff {
			continue
		}
		judgement := workflows.ReadJudgement(e.Output)
		if judgement.NeedsHuman || judgement.Verdict != "" && judgement.Verdict != workflows.VerdictApprove {
			return &judgement
		}
	}
	return nil
}

// strictestGate returns the gate's policy and rails: the stricter of the
// task's pinned configuration and the active one, so a stricter publication
// applies to admitted tasks without failing them. Without a readable active
// configuration the policy is always.
func (h *Hub) strictestGate(ctx context.Context, task tasks.Task, pinned workflows.Catalog, gate workflows.Step) (string, workflows.Rails) {
	policy := workflows.GatePolicy(pinned, task.Project, task.Workflow, gate)
	rails := workflows.EffectiveRails(pinned, task.Project, task.Workflow)
	active, err := h.db.Active(ctx)
	if err != nil {
		return workflows.ApprovalAlways, rails
	}
	cfg, err := h.catalog(active)
	if err != nil {
		return workflows.ApprovalAlways, rails
	}
	w, ok := cfg.Workflows[task.Workflow]
	if !ok || !w.AllowsProject(task.Project) {
		return policy, rails
	}
	rails = workflows.StricterRails(rails, workflows.EffectiveRails(cfg, task.Project, task.Workflow))
	if step, _, ok := w.Step(gate.ID); ok && step.Kind == workflows.StepApproval {
		policy = workflows.StricterPolicy(policy, workflows.GatePolicy(cfg, task.Project, task.Workflow, step))
	}
	return policy, rails
}

// decideGate carries out an automatic decision on the pending approval of
// task. A decision that fails leaves the approval to a person.
func (h *Hub) decideGate(ctx context.Context, task tasks.Task, report riskReport) {
	if report.Outcome == workflows.GateHuman {
		return
	}
	h.autonomy.RLock()
	defer h.autonomy.RUnlock()
	if h.autonomyPaused(ctx) {
		return
	}
	ctx = tasks.WithActor(ctx, tasks.Actor{Kind: tasks.ActorAuto})
	approval, err := h.pendingApprovalOf(ctx, task.ID)
	if err == nil {
		err = h.recordGateEvent(ctx, task, tasks.ApprovalAuto, approval.ID, report, "")
	}
	if err == nil {
		switch report.Outcome {
		case workflows.GateApprove:
			_, err = h.approve(ctx, approval.ID, approval.Hash, "auto:"+report.Policy)
		case workflows.GateRequestChanges:
			_, err = h.RequestChanges(ctx, approval.ID, approval.Hash, railFeedback(report))
		}
	}
	if err != nil {
		log.Printf("task %s: automatic %s left to a person: %v", task.ID, report.Outcome, err)
	}
}

// PendingApprovals lists the approvals that wait for a person. It waits for the
// automatic decisions being taken, so that nobody is asked about one of them.
func (h *Hub) PendingApprovals(ctx context.Context) ([]tasks.Approval, error) {
	h.gates.Lock()
	defer h.gates.Unlock()
	return h.db.Approvals(ctx)
}

func (h *Hub) pendingApprovalOf(ctx context.Context, taskID string) (tasks.Approval, error) {
	approvals, err := h.db.Approvals(ctx)
	if err != nil {
		return tasks.Approval{}, err
	}
	if i := slices.IndexFunc(approvals, func(a tasks.Approval) bool { return a.TaskID == taskID }); i >= 0 {
		return approvals[i], nil
	}
	return tasks.Approval{}, fmt.Errorf("task %s has no pending approval", taskID)
}

// recordGateEvent records an approval_auto or approval_forced event of at
// most maxRiskEventBytes, dropping facts from the end to fit. A forced
// approval passes the person's reason; an automatic one passes "".
func (h *Hub) recordGateEvent(ctx context.Context, task tasks.Task, kind tasks.EventKind, approvalID string, report riskReport, reason string) error {
	value := struct {
		ApprovalID string               `json:"approval_id,omitempty"`
		Policy     string               `json:"policy"`
		Outcome    string               `json:"outcome"`
		Facts      []string             `json:"facts"`
		Judge      *workflows.Judgement `json:"judge,omitempty"`
		Reason     string               `json:"reason,omitempty"`
	}{ApprovalID: approvalID, Policy: report.Policy, Outcome: report.Outcome, Judge: report.Judge, Reason: clip(reason, 1<<10)}
	for _, f := range report.Facts {
		value.Facts = append(value.Facts, f.String())
	}
	if value.Facts == nil {
		value.Facts = []string{}
	}
	for {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if len(data) <= maxRiskEventBytes || len(value.Facts) == 0 {
			return h.db.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: kind, Step: task.Step, Data: data})
		}
		value.Facts = value.Facts[:len(value.Facts)-1]
	}
}

// railFeedback is the change request the gate sends back for a block.
func railFeedback(report riskReport) string {
	return "The hub's rails block this change, so it cannot be approved:\n- " + strings.Join(report.Why, "\n- ") +
		"\nRemove the blocked content and keep the rest of the work."
}

// patchFile is one file of a Git patch.
type patchFile struct {
	path    string
	deleted bool
	added   []string
	// created marks a new file; removed counts its deleted lines.
	created bool
	removed int
	// renamedFrom is the old path of a renamed file. The old path is also listed
	// as a deleted file with moved set.
	renamedFrom string
	moved       bool
}

// patchChange is what a Git patch changes.
type patchChange struct {
	files          []patchFile
	added, removed int
	// unread marks a non-empty patch without a file header.
	unread bool
}

func (c patchChange) paths() []string {
	paths := make([]string, len(c.files))
	for i, f := range c.files {
		paths[i] = f.path
	}
	return paths
}

// changedFiles lists the files of the patch with their status and line counts.
func (c patchChange) changedFiles() []workflows.ChangedFile {
	var files []workflows.ChangedFile
	for _, f := range c.files {
		if f.moved {
			continue
		}
		status := workflows.ChangeModified
		switch {
		case f.deleted:
			status = workflows.ChangeDeleted
		case f.created:
			status = workflows.ChangeAdded
		case f.renamedFrom != "":
			status = workflows.ChangeRenamed
		}
		files = append(files, workflows.ChangedFile{Path: f.path, Status: status, From: f.renamedFrom, Added: len(f.added), Removed: f.removed})
	}
	return files
}

// parsePatch reads the files, deletions and added lines of the patch that
// Workspace.Evidence returns. Renamed files list their new path, and their
// old path as a deleted file.
func parsePatch(diff []byte) patchChange {
	var change patchChange
	var current *patchFile
	inHunk := false
	scanner := bufio.NewScanner(bytes.NewReader(diff))
	scanner.Buffer(make([]byte, 0, 64<<10), len(diff)+1)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			from, to := headerPaths(strings.TrimPrefix(line, "diff --git "))
			if from != to && from != "" {
				change.files = append(change.files, patchFile{path: from, deleted: true, moved: true})
			} else {
				from = ""
			}
			change.files = append(change.files, patchFile{path: to, renamedFrom: from})
			current, inHunk = &change.files[len(change.files)-1], false
		case current == nil:
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case !inHunk && strings.HasPrefix(line, "deleted file mode"):
			current.deleted = true
		case !inHunk && strings.HasPrefix(line, "new file mode"):
			current.created = true
		case inHunk && strings.HasPrefix(line, "+"):
			current.added = append(current.added, line[1:])
			change.added++
		case inHunk && strings.HasPrefix(line, "-"):
			current.removed++
			change.removed++
		}
	}
	change.unread = len(bytes.TrimSpace(diff)) > 0 && len(change.files) == 0
	return change
}

// headerPaths returns the two paths of a diff --git header: "a/x b/y", with
// each side quoted by Git when it has special characters.
func headerPaths(header string) (string, string) {
	var sides []string
	for rest := header; rest != ""; rest = strings.TrimPrefix(rest, " ") {
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				break
			}
			side, _ := strconv.Unquote(quoted)
			sides, rest = append(sides, side), rest[len(quoted):]
			continue
		}
		if len(sides) == 0 {
			// "a/NAME b/NAME" splits in the middle, which stays right when a
			// directory name contains " b/".
			if middle := len(rest) / 2; rest[middle] == ' ' && strings.HasPrefix(rest, "a/") && rest[middle+1:] == "b/"+rest[2:middle] {
				sides, rest = append(sides, rest[:middle], rest[middle+1:]), ""
				continue
			}
			// Unquoted a/ side: the b/ side starts at the last " b/".
			if i := strings.LastIndex(rest, " b/"); i >= 0 {
				sides, rest = append(sides, rest[:i]), rest[i+1:]
				continue
			}
		}
		sides, rest = append(sides, rest), ""
	}
	if len(sides) != 2 {
		return "", strings.TrimPrefix(header, "a/")
	}
	return strings.TrimPrefix(sides[0], "a/"), strings.TrimPrefix(sides[1], "b/")
}

// railFacts rates a change against effective rails.
func railFacts(rails workflows.Rails, change patchChange) []workflows.RiskFact {
	var facts []workflows.RiskFact
	add := func(level, rule, detail string) {
		f := workflows.RiskFact{Level: level, Rule: rule, Detail: clip(detail, maxRiskDetailBytes)}
		if len(facts) < maxRiskFacts && !slices.Contains(facts, f) {
			facts = append(facts, f)
		}
	}
	if len(change.files) == 0 && !change.unread {
		add(workflows.RiskElevated, "diff", "the change is empty")
	}
	if change.unread {
		// Without a readable patch no rail can be checked.
		add(workflows.RiskRequire, "diff", "the change could not be read as a patch")
	}
	secrets := secretPatterns(rails.Secrets.Patterns)
	deleted := 0
	for _, f := range change.files {
		if f.deleted && !f.moved {
			deleted++
		}
		if pattern, ok := firstMatch(rails.Paths.Deny, f.path); ok {
			add(workflows.RiskBlock, "paths.deny", f.path+" matches "+pattern)
		}
		for _, line := range f.added {
			for _, s := range secrets {
				if s.pattern.MatchString(line) {
					add(workflows.RiskBlock, "secrets", s.name+" in "+f.path)
				}
			}
		}
		if pattern, ok := firstMatch(rails.Paths.RequireApproval, f.path); ok {
			add(workflows.RiskRequire, "paths.require_approval", f.path+" matches "+pattern)
		}
		if !f.deleted && slices.Contains(dependencyManifests, path.Base(f.path)) {
			add(workflows.RiskElevated, "dependencies", f.path)
		}
	}
	lines := change.added + change.removed
	if limit := rails.Diff.MaxLines; limit > 0 && lines > limit {
		add(workflows.RiskBlock, "diff.max_lines", fmt.Sprintf("%d changed lines, more than %d", lines, limit))
	}
	if limit := rails.Diff.MaxDeletedFiles; limit > 0 && deleted > limit {
		add(workflows.RiskBlock, "diff.max_deleted_files", fmt.Sprintf("%d deleted files, more than %d", deleted, limit))
	}
	if limit := rails.Diff.RequireApprovalOverLines; limit > 0 && lines > limit {
		add(workflows.RiskRequire, "diff.require_approval_over_lines", fmt.Sprintf("%d changed lines, more than %d", lines, limit))
	}
	slices.SortStableFunc(facts, func(a, b workflows.RiskFact) int { return riskRank(a.Level) - riskRank(b.Level) })
	return facts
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

// confined reports whether the agent steps before a gate ran without the
// network or effect tools, each edit-capable step declared the paths it
// touches, and every changed path lies inside them. A touch ending in "/"
// covers its descendants.
func confined(cfg workflows.Catalog, steps []workflows.Step, inputs json.RawMessage, change patchChange) bool {
	if change.unread {
		return false
	}
	effects := map[string]bool{}
	for _, tool := range cfg.Tools {
		effects[tool.Name] = tool.Effect
	}
	var touches []string
	for _, step := range steps {
		if step.Kind != workflows.StepAgent {
			continue
		}
		profiles := stepProfiles(cfg, step)
		editor := false
		for _, name := range profiles {
			profile := cfg.Profiles[name]
			if profile.Network || slices.ContainsFunc(profile.Tools, func(grant string) bool {
				tool, _, _ := strings.Cut(grant, ".")
				return effects[grant] || effects[tool]
			}) {
				return false
			}
			editor = editor || profile.Access == workflows.AccessEdit || profile.Access == workflows.AccessEditAndRun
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
	for _, name := range change.paths() {
		if !slices.ContainsFunc(touches, func(touch string) bool {
			return name == touch || (strings.HasSuffix(touch, "/") && strings.HasPrefix(name, touch))
		}) {
			return false
		}
	}
	return true
}

func clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "")
}
