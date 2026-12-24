package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/handoff"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func (h *Hub) executeStep(ctx context.Context, cfg workflows.Catalog, project workflows.Project, task tasks.Task, step workflows.Step, workspace, artifacts, base string, prior map[string]workflows.StepEvidence, stream *stepOutput, fixAttempt int, failure *checkError, feedback string) (workflows.StepEvidence, error) {
	if step.Kind == workflows.StepAgent && step.Profile == "" {
		// Role steps reach this point with the assigned member's profile.
		return workflows.StepEvidence{}, fmt.Errorf("step %s: no team member is assigned to role %q", step.ID, step.Role)
	}
	stepArtifacts := artifacts
	if fixAttempt > 0 {
		// A separate directory keeps retries from overwriting the original artifacts
		// or colliding with another step ID.
		stepArtifacts = filepath.Join(artifacts, fmt.Sprintf(".fix-%d", fixAttempt))
		if err := os.MkdirAll(stepArtifacts, 0o700); err != nil {
			return workflows.StepEvidence{}, err
		}
	}
	logPath := statedir.FreshLog(stepArtifacts, step.ID)
	agentStep := agents.Step{Workspace: workspace, LogPath: logPath}
	var (
		name string
		opts agents.Options
		// profileName and provider stay empty for check steps, which consume nothing.
		profileName, provider string
		continuing            bool
	)
	switch step.Kind {
	case workflows.StepAgent:
		agentStep.Output = step.Output
		var err error
		if agentStep.DenyRead, agentStep.AllowRead, err = h.files.Private(task.ID); err != nil {
			return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
		}
		profile := cfg.Profiles[step.Profile]
		name = profile.Adapter
		opts.Executable = profile.Executable
		for _, tool := range cfg.Tools {
			if tool.Kind != "mcp" || tool.Mode != "direct" {
				continue
			}
			granted := false
			for _, grant := range profile.Tools {
				if grant == tool.Name || grant == tool.Name+".*" || (strings.HasPrefix(grant, tool.Name+".") && slices.Contains(tool.Expose, strings.TrimPrefix(grant, tool.Name+"."))) {
					granted = true
					break
				}
			}
			if !granted {
				continue
			}
			server := agents.MCPServer{Name: tool.Name, Command: tool.Command, Args: tool.Args}
			env, withheld, err := process.ResolveEnv(tool.Env)
			if err != nil {
				return workflows.StepEvidence{}, fmt.Errorf("direct MCP server %s: %w", tool.Name, err)
			}
			if len(withheld) > 0 {
				log.Printf("task %s: direct MCP server %s: withheld reserved environment %s", task.ID, tool.Name, strings.Join(withheld, ", "))
			}
			server.Env = env
			agentStep.MCPServers = append(agentStep.MCPServers, server)
		}
		agentStep.Skills = profile.Skills
		agentStep.Model = profile.Model
		if stream.model != "" {
			agentStep.Model = stream.model
		}
		agentStep.Access = profile.Access
		agentStep.Network = profile.Network
		agentStep.Timeout = profile.Timeout
		agentStep.MaxTurns = profile.MaxTurns
		sessionKey := step.Profile
		if len(profile.Models) > 1 {
			sessionKey += "/" + agentStep.Model
		}
		stream.attempt.profile = sessionKey
		if stream.modelFallback {
			stream.attempt.discardProfileSessions(step.Profile)
		}
		stream.attempt.fresh = cfg.Workflows[task.Workflow].Fresh(step)
		continuing = step.Output != nil && step.CompletionStatus
		if continuing {
			// Continuations and revision resumes use an explicit session, never the
			// legacy provider session, and stay out of the quota ledger.
			agentStep.PersistSession = true
			stream.attempt.fresh = true
			agentStep.Session = stream.resumeRevision
		}
		if !stream.attempt.fresh && fixAttempt == 0 && !stream.modelFallback {
			agentStep.Session = stream.attempt.takeSession(sessionKey)
		}
		provider = profile.Adapter
		profileName = step.Profile
		stream.bindProfile = func(ctx context.Context) func() {
			return h.bindAgentProfile(ctx, task, step.Profile)
		}
		instructions := profile.Instructions
		if tokenFile := h.agentTokenFile(task); tokenFile != "" && h.socketPath != "" {
			agentStep.Env = append(agentStep.Env,
				"GOWORKER_SOCKET="+h.socketPath,
				"GOWORKER_AGENT_TOKEN_FILE="+tokenFile,
			)
			if exe, err := os.Executable(); err == nil {
				if resolved, err := filepath.EvalSymlinks(exe); err == nil {
					exe = resolved
				}
				agentStep.PathPrepend = append(agentStep.PathPrepend, filepath.Dir(exe))
			}
			if instructions != "" {
				instructions = agentPreamble() + "\n\n" + instructions
			} else {
				instructions = agentPreamble()
			}
		}
		if profile.Access == workflows.AccessReadOnly {
			prior = h.withChangedFiles(step, prior)
		}
		agentStep.Prompt = workflows.Prompt(instructions, step, task.Inputs, prior, cfg.Language)
		if feedback != "" {
			agentStep.Prompt = revisionPrompt(agentStep.Prompt, feedback)
		}
		if last, ok := prior[step.ID]; ok && step.Rework != nil && last.Handoff {
			agentStep.Prompt = secondReviewPrompt(agentStep.Prompt, reworkFeedback(last.Output))
		}
		if stream.digest != "" {
			agentStep.Prompt = coordinatorPrompt(agentStep.Prompt, stream.digest)
		}
		if failure != nil {
			touches, output := step.Context.ResolveTouches(task.Inputs), checks.RepairExcerpt(h.checkBody(failure.Log), failure.Output)
			if failure.parsed && len(touches) > 0 {
				agentStep.Prompt = workflows.ScopedFixPrompt(agentStep.Prompt, output, touches, failure.Failures)
			} else {
				agentStep.Prompt = workflows.FixPrompt(agentStep.Prompt, output)
			}
		}
		switch {
		case stream.modelFallback:
			agentStep.Prompt = modelFallbackPreamble + agentStep.Prompt
		case stream.cut && workflows.CanEdit(profile.Access):
			agentStep.Prompt = cutPreamble + agentStep.Prompt
		}
	case workflows.StepCheck:
		name = checkAdapter
		opts.Argv = project.Check.Argv
		agentStep.Timeout = project.Check.Timeout
	default:
		return workflows.StepEvidence{}, fmt.Errorf("unsupported step type %q", step.Kind)
	}
	var checkStart time.Time
	if step.Kind == workflows.StepCheck {
		release, queued, err := h.holdCheckSlot(ctx, task, project, step, stream.index)
		if err != nil {
			return workflows.StepEvidence{}, err
		}
		defer release()
		stream.check = checkTiming{QueuedMS: queued.Milliseconds()}
		checkStart = h.now()
	}
	agent, err := h.newAgent(name, opts)
	if err != nil {
		return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
	}
	maxContinues := cfg.Profiles[step.Profile].MaxContinues
	var data workflows.StepEvidence
	continuation := 0
	for {
		if step.Kind == workflows.StepAgent {
			if err := h.checkBudget(ctx, task, cfg, stream.index); err != nil {
				return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
			}
		}
		invoked := agent
		var recorder *handoff.Recorder
		if step.Kind == workflows.StepAgent && step.Output != nil {
			recorder = &handoff.Recorder{Agent: agent}
			invoked = recorder
		}
		stepStarted := h.now()
		result, err := stream.run(ctx, invoked, agentStep)
		stepDuration := h.now().Sub(stepStarted)
		var usage storage.StepUsage
		if step.Kind == workflows.StepAgent {
			observed := result.Usage
			if !observed.Known && stream.attempt.step != nil {
				observed = *stream.attempt.step
			}
			usage = stream.attempt.endStep(result, stream.index, step.ID, stream.member, profileName, provider, agentStep.Model, stepStarted, stepDuration)
			stream.attempt.usage = &usageObservation{stepID: step.ID, step: stream.index, usage: observed,
				promptBytes: len(agentStep.Prompt), fixAttempt: fixAttempt, continuation: continuation}
			stream.attempt.flushUsage(ctx)
		}
		if err != nil {
			if step.Kind == workflows.StepAgent {
				err = h.classifyFailure(ctx, stream.attempt, provider, agentStep.Model, err)
			}
			return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
		}
		logRel, err := h.files.Relative(agentStep.LogPath)
		if err != nil {
			return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
		}
		data = workflows.StepEvidence{Step: step.ID, Log: logRel, Output: result.Output}
		if result.ExitCode != 0 {
			if step.Kind == workflows.StepCheck {
				stream.check.DurationMS = h.now().Sub(checkStart).Milliseconds()
				data.Output = checks.Excerpt(h.checkBody(logRel), process.Clip(data.Output, process.OutputLimit))
				return workflows.StepEvidence{}, &checkError{StepEvidence: data, ExitCode: result.ExitCode}
			}
			err = fmt.Errorf("step %s failed with exit status %d; see %s", step.ID, result.ExitCode, logRel)
			if step.Kind == workflows.StepAgent {
				if result.Failure != "" {
					err = fmt.Errorf("%w\n%s", err, result.Failure)
				}
				err = h.classifyFailure(ctx, stream.attempt, provider, agentStep.Model, err)
			}
			return workflows.StepEvidence{}, err
		}
		if step.Kind != workflows.StepAgent || step.Output == nil {
			break
		}
		report := result.Output
		if recorder.Last != "" {
			report = recorder.Last
		}
		editing := workflows.CanEdit(agentStep.Access)
		if editing && !continuing {
			// Without a continuation budget an incomplete status is final. The byte
			// limit and strict parsing apply before a bare status counts.
			bare, err := handoff.BareIncomplete(report, *step.Output)
			if err != nil {
				return workflows.StepEvidence{}, err
			}
			if bare {
				stream.attempt.recordReason(ctx, step.ID, stream.index, reasonIncomplete)
				return workflows.StepEvidence{}, fmt.Errorf("%s: step %s is still incomplete after %d continuations; see %s", reasonIncomplete, step.ID, maxContinues, logRel)
			}
		}
		answer, incomplete, err := handoff.Extract(report, *step.Output, continuing)
		if err != nil {
			return workflows.StepEvidence{}, err
		}
		if !incomplete && !continuing && editing && handoff.Incomplete(answer) {
			stream.attempt.recordReason(ctx, step.ID, stream.index, reasonIncomplete)
			return workflows.StepEvidence{}, fmt.Errorf("%s: step %s is still incomplete after %d continuations; see %s", reasonIncomplete, step.ID, maxContinues, logRel)
		}
		session := result.SessionID
		switch {
		case session == "":
			session = agentStep.Session
		case agentStep.Session != "" && session != agentStep.Session:
			session = ""
		}
		if !incomplete {
			data.Output, data.Handoff = string(answer), true
			if agentStep.PersistSession && session != "" {
				stream.reviseSession = sessionRef{step.Profile, stream.member + ":" + session}.String()
			}
			break
		}
		if session == "" {
			return workflows.StepEvidence{}, fmt.Errorf("continuation_session_unavailable: step %s reported no usable provider session; see %s", step.ID, logRel)
		}
		if err := h.requireStep(ctx, task, cfg, step.ID); err != nil {
			return workflows.StepEvidence{}, err
		}
		// Persist the finished invocation's usage observation before the next one starts.
		stream.attempt.flushUsage(ctx)
		next := storage.Continuation{StepID: step.ID, Profile: profileName, Provider: provider, PreviousLog: logRel, FixAttempt: fixAttempt}
		if err := h.db.RecordContinuation(ctx, task.ID, task.AttemptID, stream.index, maxContinues, next, usage); err != nil {
			if errors.Is(err, storage.ErrContinueLimit) {
				stream.attempt.recordReason(ctx, step.ID, stream.index, reasonIncomplete)
				return workflows.StepEvidence{}, fmt.Errorf("%s: step %s is still incomplete after %d continuations; see %s", reasonIncomplete, step.ID, maxContinues, logRel)
			}
			return workflows.StepEvidence{}, err
		}
		stream.attempt.dropLastPending()
		continuation++
		agentStep.Prompt, agentStep.Session = continuationPrompt, session
		agentStep.LogPath = statedir.FreshLog(stepArtifacts, step.ID)
	}
	if step.Kind == workflows.StepCheck {
		var lintErr error
		if len(project.Lint.Argv) > 0 {
			lintErr = h.runLint(ctx, stream, project.Lint, step.ID, stepArtifacts, workspace)
		}
		stream.check.DurationMS = h.now().Sub(checkStart).Milliseconds()
		if lintErr != nil {
			var failed *checkError
			if errors.As(lintErr, &failed) {
				return workflows.StepEvidence{}, lintErr
			}
			return workflows.StepEvidence{}, fmt.Errorf("step %s: lint: %w", step.ID, lintErr)
		}
	}
	if err := h.captureStepEvidence(ctx, project.Root, workspace, artifacts, base, &data); err != nil {
		return workflows.StepEvidence{}, err
	}
	if mustChange(step, agentStep.Access) {
		reportAbs, err := h.files.Absolute(data.Report)
		if err != nil {
			return workflows.StepEvidence{}, fmt.Errorf("step %s: %w", step.ID, err)
		}
		info, err := os.Stat(reportAbs)
		if err != nil {
			return workflows.StepEvidence{}, fmt.Errorf("step %s: read workspace diff: %w", step.ID, err)
		}
		if info.Size() == 0 {
			stream.attempt.recordReason(ctx, step.ID, stream.index, reasonNoChanges)
			return workflows.StepEvidence{}, fmt.Errorf("%s: the agent made no changes; step %s; see %s", reasonNoChanges, step.ID, data.Log)
		}
	}
	return data, nil
}

// Stable reason codes for an edit step that must not reach approval.
const (
	reasonNoChanges  = "no_changes"
	reasonIncomplete = "incomplete"
)

// mustChange reports whether an editing agent step has to leave a non-empty
// workspace diff. Every workflow ends in approval or delivery of that diff, so
// only allow_empty exempts a step.
func mustChange(step workflows.Step, access string) bool {
	return step.Kind == workflows.StepAgent && !step.AllowEmpty && workflows.CanEdit(access)
}

// recordReason adds a feed observation that names why a step failed.
func (a *attemptOutput) recordReason(ctx context.Context, stepID string, index int, reason string) {
	payload := agentPayload{AttemptID: a.task.AttemptID, StepID: stepID, Reason: reason}
	switch reason {
	case reasonNoChanges:
		payload.Text = "the agent made no changes"
	default:
		payload.Text = "the agent reported unfinished work"
	}
	a.persist(ctx, []tasks.Event{payload.event(tasks.AgentError, index)})
}

// withChangedFiles returns prior with the changed files of the latest step the
// prompt includes, read from the patch the hub already captured. It returns
// prior itself when there is no readable change.
func (h *Hub) withChangedFiles(step workflows.Step, prior map[string]workflows.StepEvidence) map[string]workflows.StepEvidence {
	for _, id := range slices.Backward(step.From) {
		last, ok := prior[id]
		if !ok || last.Report == "" {
			continue
		}
		reportAbs, err := h.files.Absolute(last.Report)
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
