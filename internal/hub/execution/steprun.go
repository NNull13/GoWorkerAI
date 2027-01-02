package execution

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/handoff"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// StepRun is one run of an agent or check step: the original one or a fix
// attempt.
type StepRun struct {
	*TaskRun
	Step   workflows.Step
	Stream *output.Step
	// FixAttempt is zero for the original run; failure is the check that a fix
	// attempt repairs.
	fixAttempt int
	failure    *CheckError
	feedback   string // what a reviewer asked for, if anything
	digest     string // what woke a coordinator, if anything
}

// Run runs an agent, check, or tool step once and returns its evidence.
func (s *StepRun) Run(ctx context.Context) (workflows.StepEvidence, error) {
	switch s.Step.Kind {
	case workflows.StepAgent:
		if s.Cfg.Profiles[s.Step.Profile].Access == workflows.AccessReadOnly {
			return s.runReadOnly(ctx)
		}
		return s.runAgent(ctx)
	case workflows.StepCheck:
		return s.runCheck(ctx)
	case workflows.StepTool:
		return s.runTool(ctx)
	default:
		return workflows.StepEvidence{}, fmt.Errorf("unsupported step type %q", s.Step.Kind)
	}
}

// runReadOnly is runAgent for a step that must leave the workspace as it was.
func (s *StepRun) runReadOnly(ctx context.Context) (workflows.StepEvidence, error) {
	if ws, ok := s.Tree.Workspaces.(readOnlyWorkspace); ok {
		if err := ws.BeginReadOnly(ctx, s.Tree.Project, s.Tree.Path, s.Tree.Artifacts, s.Tree.Base, s.Step.ID); err != nil {
			return workflows.StepEvidence{}, fmt.Errorf("record the workspace before step %s: %w", s.Step.ID, err)
		}
	}
	data, err := s.runAgent(ctx)
	if errors.Is(err, agents.ErrUncertain) || ctx.Err() != nil {
		// The record stays for the next attempt or for the recovery of the task.
		if err == nil {
			err = context.Cause(ctx)
		}
		return workflows.StepEvidence{}, err
	}
	if changed := s.checkReadOnly(ctx, s.Stream.Index); changed != nil {
		return workflows.StepEvidence{}, changed
	}
	return data, err
}

// profile returns the profile of the step, on the adapter and model that were
// chosen for it.
func (s *StepRun) profile() workflows.Profile {
	profile := s.Cfg.Profiles[s.Step.Profile]
	if s.Stream.Choice.Adapter != "" {
		profile = profile.On(s.Stream.Choice)
	}
	return profile
}

// logDir returns the directory for the logs of this run. A separate one keeps
// retries from overwriting the original artifacts or colliding with another
// step ID.
func (s *StepRun) logDir() (string, error) {
	if s.fixAttempt == 0 {
		return s.Tree.Artifacts, nil
	}
	dir := filepath.Join(s.Tree.Artifacts, fmt.Sprintf(".fix-%d", s.fixAttempt))
	return dir, os.MkdirAll(dir, 0o700)
}

// runAgent invokes the agent of the step, and continues its session while it
// reports unfinished work.
func (s *StepRun) runAgent(ctx context.Context) (workflows.StepEvidence, error) {
	step := s.Step
	if step.Profile == "" {
		// Role steps reach this point with the assigned member's profile.
		return workflows.StepEvidence{}, fmt.Errorf("step %s: no team member is assigned to role %q", step.ID, step.Role)
	}
	logs, err := s.logDir()
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	profile := s.profile()
	call, err := s.agentCall(ctx, profile)
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	call.LogPath = statedir.FreshLog(logs, step.ID)
	if call.BuildCache != "" && s.Runner.Caches != nil {
		defer s.Runner.Caches.Use(ctx, s.task.Project)()
	}
	agent, err := s.Runner.NewAgent(profile.Adapter, agents.Options{Executable: profile.Executable})
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	timeouts, err := s.restoreTimeouts(ctx)
	if err != nil {
		return workflows.StepEvidence{}, err
	}
	original := call
	if timeouts.active && timeouts.FixAttempt == s.fixAttempt {
		s.freshAfterTimeout(&call, profile, false)
	}
	var data workflows.StepEvidence
	asked := false
	for continuation := 0; ; continuation++ {
		done, err := s.invokeWithTimeouts(ctx, agent, &call, original, continuation, &timeouts)
		if err != nil {
			return workflows.StepEvidence{}, err
		}
		if err := s.asked(done.report); err != nil {
			return workflows.StepEvidence{}, err
		}
		data = done.evidence
		if step.Output == nil {
			if err := statedir.SaveAnswer(call.LogPath, done.report); err != nil {
				// The work is done, and its evidence has the end of the answer.
				log.Printf("keep the answer of task %s step %s: %v", s.task.ID, step.ID, err)
			}
			break
		}
		answer, incomplete, err := s.readHandoff(ctx, done, profile)
		if invalid := (*handoff.InvalidError)(nil); errors.As(err, &invalid) && !asked {
			// Only the answer is wrong, such as a missing quote: the work stays.
			asked = true
			again := call
			again.Prompt = workflows.AnswerAgain(done.report, invalid.Error(), *step.Output, s.continues())
			again.Session, again.PersistSession, again.Skills, again.MCPServers = "", false, nil, nil
			again.Env, again.PathPrepend, again.Rules = nil, nil, ""
			again.LogPath = statedir.FreshLog(logs, step.ID)
			worked := done.session
			if done, err = s.invokeWithTimeouts(ctx, agent, &again, again, continuation, &timeouts); err != nil {
				return workflows.StepEvidence{}, err
			}
			done.session = worked // the one that knows the work
			answer, incomplete, err = s.readHandoff(ctx, done, profile)
		}
		if err != nil {
			return workflows.StepEvidence{}, err
		}
		session := keptSession(call.Session, done.session)
		if !incomplete {
			data.Output, data.Handoff, data.Reply = string(answer), true, nil
			if call.PersistSession && session != "" {
				s.Stream.ReviseSession = output.SessionRef{Profile: step.Profile, ID: s.Stream.Seat() + ":" + session}.String()
			}
			break
		}
		if session == "" {
			return workflows.StepEvidence{}, fmt.Errorf("continuation_session_unavailable: step %s reported no usable provider session; see %s", step.ID, data.Log)
		}
		if err := s.recordContinuation(ctx, done, profile, nil); err != nil {
			return workflows.StepEvidence{}, err
		}
		call.Prompt, call.Session = prompts.Continuation, session
		call.LogPath = statedir.FreshLog(logs, step.ID)
	}
	if err := s.capture(ctx, &data); err != nil {
		return workflows.StepEvidence{}, err
	}
	if err := s.requireChange(ctx, data, profile); err != nil {
		return workflows.StepEvidence{}, err
	}
	return data, nil
}

// keptSession returns the session that a next invocation can continue: none
// when the provider answered from another one than it was given.
func keptSession(given, reported string) string {
	if reported == "" || given == "" || reported == given {
		return cmp.Or(reported, given)
	}
	return ""
}

// continues reports whether the step may report unfinished work and go on.
func (s *StepRun) continues() bool { return s.Step.Output != nil && s.Step.CompletionStatus }

// agentCall returns the first invocation of the step's agent, without its log.
func (s *StepRun) agentCall(ctx context.Context, profile workflows.Profile) (agents.Step, error) {
	step, attempt := s.Step, s.Stream.Attempt
	call := agents.Step{
		Workspace: s.Tree.Path, Output: step.Output, Skills: profile.Skills, Model: profile.Model, Effort: profile.Effort,
		Access: profile.Access, Network: profile.Network, Timeout: profile.Timeout, MaxTurns: profile.MaxTurns,
	}
	var err error
	if call.DenyRead, call.AllowRead, err = s.Runner.Files.Private(s.task.ID); err != nil {
		return agents.Step{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	if profile.Access == workflows.AccessEditAndRun {
		if call.BuildCache, err = s.Runner.Files.BuildCache(s.task.Project); err != nil {
			return agents.Step{}, fmt.Errorf("step %s: %w", step.ID, err)
		}
	}
	if call.MCPServers, err = s.mcpServers(profile); err != nil {
		return agents.Step{}, err
	}
	if call.Rules, err = s.projectRules(ctx, profile.Adapter); err != nil {
		return agents.Step{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	attempt.Profile = step.Profile
	if len(profile.Choices()) > 1 {
		attempt.Profile += "/" + models.ChoiceName(profile, s.Stream.Choice)
	}
	if s.Stream.ModelFallback {
		attempt.DiscardProfileSessions(step.Profile)
	}
	attempt.Fresh = s.workflow.Fresh(step)
	if s.continues() {
		// Continuations and revision resumes use an explicit session, never the
		// legacy provider session, and stay out of the quota ledger.
		call.PersistSession, call.Session = true, s.Stream.ResumeRevision
		attempt.Fresh = true
	}
	if !attempt.Fresh && s.fixAttempt == 0 && !s.Stream.ModelFallback {
		call.Session = attempt.TakeSession(attempt.Profile)
	}
	s.Stream.BindProfile = func(ctx context.Context) func() {
		return s.Runner.Sessions.BindProfile(ctx, s.task, step.Profile)
	}
	instructions := profile.Instructions
	if tokenFile := s.Runner.Sessions.TokenFile(s.task); tokenFile != "" && s.Runner.SocketPath != "" {
		call.Env = []string{"GOWORKER_SOCKET=" + s.Runner.SocketPath, "GOWORKER_AGENT_TOKEN_FILE=" + tokenFile}
		if exe, err := os.Executable(); err == nil {
			if resolved, err := filepath.EvalSymlinks(exe); err == nil {
				exe = resolved
			}
			call.PathPrepend = []string{filepath.Dir(exe)}
		}
		if instructions != "" {
			instructions = "\n\n" + instructions
		}
		instructions = sessions.Preamble() + s.grantedTools(profile) + s.launchedWorkflows() + s.reachedProjects() + instructions
	}
	call.Prompt = s.prompt(instructions, profile.Access)
	return call, nil
}

// withoutLast leaves out the last request when it is the feedback that the step
// already gets on its own.
func withoutLast(requests []string, feedback string) []string {
	if last := len(requests) - 1; last >= 0 && requests[last] == feedback {
		return requests[:last]
	}
	return requests
}

// prompt returns the prompt of the step's first invocation.
func (s *StepRun) prompt(instructions, access string) string {
	step, prior := s.Step, s.evidence.Latest
	if access == workflows.AccessReadOnly {
		prior = s.Runner.withChangedFiles(step, prior)
	}
	if name := s.workflow.WorkName(s.task.Inputs); name != "" && s.task.BaseTaskID == "" {
		step.Prompt += prompts.Work
	} else if s.inheritsChanges() {
		step.Prompt += prompts.Branch
	}
	step.Prompt += prompts.Acceptance(step, s.task.Acceptance, access)
	prompt := workflows.Prompt(instructions, step, s.task.Inputs, prior, s.Cfg.Language)
	if s.mayAsk() {
		prompt += prompts.MayAsk
	}
	if asked := withoutLast(s.evidence.Asked, s.feedback); len(asked) > 0 {
		prompt = prompts.Asked(prompt, asked)
	}
	if railed := withoutLast(s.evidence.Railed, s.feedback); len(railed) > 0 {
		prompt = prompts.Railed(prompt, railed)
	}
	if len(s.evidence.Answers) > 0 {
		prompt = prompts.Answered(prompt, s.evidence.Answers)
	}
	if s.feedback != "" {
		prompt = prompts.Revision(prompt, s.feedback)
	}
	if last, ok := prior[step.ID]; ok && step.Rework != nil && last.Handoff {
		prompt = prompts.SecondReview(prompt, evidence.ReworkFeedback(last.Output))
	}
	if s.digest != "" {
		prompt = prompts.Coordinator(prompt, s.digest)
	}
	if failure := s.failure; failure != nil {
		touches, printed := step.Context.ResolveTouches(s.task.Inputs), checks.RepairExcerpt(s.Runner.CheckBody(failure.Log), failure.Output)
		if failure.Parsed && len(touches) > 0 {
			prompt = workflows.ScopedFixPrompt(prompt, printed, touches, failure.Failures)
		} else {
			prompt = workflows.FixPrompt(prompt, printed)
		}
	}
	switch {
	case s.Stream.ModelFallback:
		return prompts.ModelFallbackPreamble + prompt
	case workflows.CanEdit(access):
		return s.Stream.Cut + prompt
	default:
		return prompt
	}
}

// invocation is what one run of the agent left.
type invocation struct {
	evidence workflows.StepEvidence
	report   string // the text that holds the handoff
	session  string // the session that the provider reported
	usage    storage.StepUsage
}

// invoke runs the agent once and records what it used.
func (s *StepRun) invoke(ctx context.Context, agent agents.Agent, call agents.Step, continuation int) (invocation, error) {
	h, step, attempt := s.Runner, s.Step, s.Stream.Attempt
	provider := s.profile().Adapter
	if err := h.Budgets.CheckBudget(ctx, s.task, s.Cfg, s.Stream.Index); err != nil {
		return invocation{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	recorder := &handoff.Recorder{Agent: agent}
	started := h.Now()
	result, err := s.Stream.Run(ctx, recorder, call)
	duration := h.Now().Sub(started)
	observed := result.Usage
	if !observed.Known && attempt.Step != nil {
		observed = *attempt.Step
	}
	usage := attempt.EndStep(result, s.Stream.Index, step.ID, s.Stream.Member, step.Profile, provider, call.Model, call.Effort, started, duration)
	attempt.Usage = &output.UsageObservation{StepID: step.ID, Step: s.Stream.Index, Usage: observed,
		PromptBytes: len(call.Prompt), FixAttempt: s.fixAttempt, Continuation: continuation}
	attempt.FlushUsage(ctx)
	if err != nil {
		if invocationTimedOut(ctx, err) {
			logRel, relErr := h.Files.Relative(call.LogPath)
			if relErr != nil {
				return invocation{}, relErr
			}
			return invocation{evidence: workflows.StepEvidence{Log: logRel}, usage: usage}, err
		}
		return invocation{}, fmt.Errorf("step %s: %w", step.ID, h.classifyFailure(ctx, attempt, provider, call.Model, err))
	}
	logRel, err := h.Files.Relative(call.LogPath)
	if err != nil {
		return invocation{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	if result.ExitCode != 0 {
		err = fmt.Errorf("step %s failed with exit status %d; see %s", step.ID, result.ExitCode, logRel)
		if result.Failure != "" {
			err = fmt.Errorf("%w\n%s", err, result.Failure)
		}
		return invocation{}, h.classifyFailure(ctx, attempt, provider, call.Model, err)
	}
	done := invocation{
		evidence: workflows.StepEvidence{Step: step.ID, Log: logRel, Output: result.Output, Reply: &result.Message},
		report:   result.Message, session: result.SessionID, usage: usage,
	}
	if recorder.Last != "" {
		done.report = recorder.Last
	}
	return done, nil
}

// readHandoff returns the typed answer in the agent's report, or that the
// agent left the work unfinished and may go on. Without a continuation budget
// unfinished work fails the step.
func (s *StepRun) readHandoff(ctx context.Context, done invocation, profile workflows.Profile) (answer []byte, incomplete bool, err error) {
	final := !s.continues() && workflows.CanEdit(profile.Access)
	if final {
		// The byte limit and strict parsing apply before a bare status counts.
		bare, err := handoff.BareIncomplete(done.report, *s.Step.Output)
		if err != nil {
			return nil, false, err
		}
		if bare {
			return nil, false, s.incomplete(ctx, profile, done.evidence.Log)
		}
	}
	answer, incomplete, err = handoff.Extract(done.report, *s.Step.Output, s.continues())
	if err != nil {
		return nil, false, err
	}
	if final && !incomplete && handoff.Incomplete(answer) {
		return nil, false, s.incomplete(ctx, profile, done.evidence.Log)
	}
	return answer, incomplete, nil
}

// incomplete records that the agent left the work unfinished and returns the
// error that fails the step.
func (s *StepRun) incomplete(ctx context.Context, profile workflows.Profile, logRel string) error {
	s.Stream.Attempt.RecordReason(ctx, s.Step.ID, s.Stream.Index, output.ReasonIncomplete)
	return fmt.Errorf("%s: step %s is still incomplete after %d continuations; see %s", output.ReasonIncomplete, s.Step.ID, profile.MaxContinues, logRel)
}

// recordContinuation stores that the agent goes on with unfinished work. It
// fails when the authority of the step changed or its continuations are spent.
func (s *StepRun) recordContinuation(ctx context.Context, done invocation, profile workflows.Profile, timeout *timeoutContinuation) error {
	if err := s.Runner.Guard.ContinueStep(ctx, s.task, s.Cfg, s.Step.ID); err != nil {
		return err
	}
	if timeout != nil {
		payload, err := json.Marshal(timeout)
		if err != nil {
			return err
		}
		// Include usage buffered by an earlier handoff repair.
		attempt := s.Stream.Attempt
		event := tasks.Event{Kind: tasks.AgentError, Step: s.Stream.Index, Data: payload}
		if err := s.Runner.Store.RecordTimeoutContinuation(ctx, s.task.ID, s.task.AttemptID, event, attempt.Pending...); err != nil {
			return err
		}
		attempt.Pending = nil
		return nil
	}
	next := storage.Continuation{StepID: s.Step.ID, Profile: s.Step.Profile, Provider: profile.Adapter, PreviousLog: done.evidence.Log, FixAttempt: s.fixAttempt}
	err := s.Runner.Store.RecordContinuation(ctx, s.task.ID, s.task.AttemptID, s.Stream.Index, profile.MaxContinues, next, done.usage)
	if errors.Is(err, storage.ErrContinueLimit) {
		return s.incomplete(ctx, profile, done.evidence.Log)
	}
	if err != nil {
		return err
	}
	s.Stream.Attempt.DropLastPending()
	return nil
}

// requireChange fails an editing step that left the workspace as it was. Every
// workflow ends in approval or delivery of the workspace diff, so only
// allow_empty exempts a step.
func (s *StepRun) requireChange(ctx context.Context, data workflows.StepEvidence, profile workflows.Profile) error {
	if s.Step.AllowEmpty || !workflows.CanEdit(profile.Access) {
		return nil
	}
	report, err := s.Runner.Files.Absolute(data.Report)
	if err != nil {
		return fmt.Errorf("step %s: %w", s.Step.ID, err)
	}
	info, err := os.Stat(report)
	if err != nil {
		return fmt.Errorf("step %s: read workspace diff: %w", s.Step.ID, err)
	}
	if info.Size() == 0 {
		s.Stream.Attempt.RecordReason(ctx, s.Step.ID, s.Stream.Index, output.ReasonNoChanges)
		if s.feedback != "" && len(withoutLast(s.evidence.Railed, s.feedback)) < len(s.evidence.Railed) {
			return fmt.Errorf("%s: nothing is left without what the rails block; step %s; see %s\n%s", output.ReasonNoChanges, s.Step.ID, data.Log, s.feedback)
		}
		return fmt.Errorf("%s: the agent made no changes; step %s; see %s", output.ReasonNoChanges, s.Step.ID, data.Log)
	}
	return nil
}

// withChangedFiles returns prior with the changed files of the latest step the
// prompt includes, read from the patch the hub already captured. It returns
// prior itself when there is no readable change.
func (h *Runner) withChangedFiles(step workflows.Step, prior map[string]workflows.StepEvidence) map[string]workflows.StepEvidence {
	for _, id := range slices.Backward(step.From) {
		last, ok := prior[id]
		if !ok || last.Report == "" {
			continue
		}
		reportAbs, err := h.Files.Absolute(last.Report)
		if err != nil {
			return prior
		}
		diff, err := os.ReadFile(reportAbs)
		if err != nil {
			return prior
		}
		last.Changed = workflows.NewChangedFiles(patch.Parse(diff).ChangedFiles())
		if last.Changed == nil {
			return prior
		}
		withChanges := maps.Clone(prior)
		withChanges[id] = last
		return withChanges
	}
	return prior
}

const timeoutReason = "timeout_continuation"
const timeoutPreamble = "A previous invocation ran out of time. "

type timeoutContinuation struct {
	Reason      string        `json:"reason"`
	StepID      string        `json:"step_id"`
	Ordinal     int           `json:"ordinal"`
	FixAttempt  int           `json:"fix_attempt"`
	PreviousLog string        `json:"previous_log"`
	Snapshot    string        `json:"snapshot,omitempty"`
	Worked      time.Duration `json:"worked_ns"`

	active bool
}

func (s *StepRun) restoreTimeouts(ctx context.Context) (timeoutContinuation, error) {
	var latest timeoutContinuation
	if s.task.ID == "" {
		return latest, nil
	}
	events, err := s.Runner.Store.Events(ctx, s.task.ID, tasks.AgentError, tasks.StepCompleted, tasks.FixAttemptCompleted)
	if err != nil {
		return latest, err
	}
	for _, event := range events {
		if event.Step != s.Stream.Index {
			continue
		}
		if event.Kind != tasks.AgentError {
			latest.active = false
			latest.Snapshot = ""
			continue
		}
		var next timeoutContinuation
		if json.Unmarshal(event.Data, &next) != nil {
			continue // An error that the agent reported, in a form of its own.
		}
		if next.Reason == timeoutReason && next.StepID == s.Step.ID {
			next.active = true
			latest = next
		}
	}
	return latest, nil
}

func invocationTimedOut(ctx context.Context, err error) bool {
	return ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, agents.ErrUncertain)
}

func (s *StepRun) freshAfterTimeout(call *agents.Step, profile workflows.Profile, timedOut bool) {
	s.Stream.Attempt.DiscardProfileSessions(s.Step.Profile)
	call.Session = ""
	editing := workflows.CanEdit(profile.Access)
	if timedOut || (!s.Stream.ModelFallback && (s.Stream.Cut == "" || !editing)) {
		preamble := timeoutPreamble
		if editing {
			preamble += prompts.ContinuePartial
		}
		call.Prompt = preamble + call.Prompt
	}
}

func (s *StepRun) invokeWithTimeouts(ctx context.Context, agent agents.Agent, call *agents.Step, original agents.Step, continuation int, previous *timeoutContinuation) (invocation, error) {
	profile := s.profile()
	editing := workflows.CanEdit(profile.Access)
	limit := 1
	if editing {
		limit = 2
	}
	for {
		if ctx.Err() != nil {
			return invocation{}, context.Cause(ctx)
		}
		done, err := s.invoke(ctx, agent, *call, continuation+previous.Ordinal)
		if ctx.Err() != nil && !errors.Is(err, agents.ErrUncertain) {
			return invocation{}, context.Cause(ctx)
		}
		if !invocationTimedOut(ctx, err) || done.evidence.Log == "" {
			return done, err
		}

		worked := previous.Worked + max(done.usage.Duration, call.Timeout)
		reason := "The continuation limit was reached"
		if previous.Ordinal < limit {
			var snapshot string
			if editing {
				snapshot, _, err = s.Tree.Snapshot(ctx)
				if err != nil {
					return invocation{}, fmt.Errorf("capture workspace: %w", err)
				}
			}
			if !editing || !previous.active || previous.FixAttempt != s.fixAttempt || snapshot != previous.Snapshot {
				next := timeoutContinuation{
					Reason: timeoutReason, StepID: s.Step.ID, Ordinal: previous.Ordinal + 1,
					FixAttempt: s.fixAttempt, PreviousLog: done.evidence.Log, Snapshot: snapshot, Worked: worked, active: true,
				}
				if err := s.recordContinuation(ctx, done, profile, &next); err != nil {
					return invocation{}, err
				}
				*previous = next
				logDir := filepath.Dir(call.LogPath)
				*call = original
				s.freshAfterTimeout(call, profile, true)
				call.LogPath = statedir.FreshLog(logDir, s.Step.ID)
				continue
			}
			reason = "The last continuation made no workspace changes"
		}
		return invocation{}, fmt.Errorf("step %s ran out of time after %s and used %d of %d automatic retries. %s. Increase the profile timeout or split the task",
			s.Step.ID, worked.Round(time.Millisecond), previous.Ordinal, limit, reason)
	}
}
