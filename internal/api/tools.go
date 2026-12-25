package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/toolbox"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

func (s *server) handleToolTry(w http.ResponseWriter, r *http.Request) {
	var req client.TryToolRequest
	if !decode(w, r, &req, client.MaxTryToolBytes) {
		return
	}
	trial, err := s.hub.TryTool(r.Context(), req.Tool, req.Secrets)
	respond(w, client.ToolTrial{Command: trial.Command, Tools: wireList(trial.Tools, func(info tools.Info) client.ToolInfo {
		return client.ToolInfo{Name: info.Name, Description: info.Description, ReadOnly: info.ReadOnly}
	})}, err)
}

func (s *server) handleSecrets(w http.ResponseWriter, _ *http.Request) {
	names, err := s.hub.SecretNames()
	respond(w, client.SecretList{Names: names}, err)
}

func (s *server) handleSetSecret(w http.ResponseWriter, r *http.Request) {
	var req client.SecretRequest
	if !decode(w, r, &req, client.MaxSecretBytes) {
		return
	}
	err := s.hub.SetSecret(r.Context(), r.PathValue("name"), req.Value)
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}

// patiently lets a request take longer than the time that the server gives to
// read one, which would cancel it.
func patiently(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetReadDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			respond(w, nil, err)
			return
		}
		next(w, r)
	}
}

func (s *server) handleFunctions(w http.ResponseWriter, r *http.Request) {
	entries, err := s.hub.Functions(r.Context())
	if err != nil {
		respond(w, nil, err)
		return
	}
	set, err := s.hub.SecretNames()
	respond(w, client.FunctionList{
		Functions: list(entries, func(e toolbox.Entry) client.Function { return wireFunction(e, set) }),
		Languages: list(s.hub.Languages(r.Context()), func(l tools.Language) client.FunctionLanguage {
			return client.FunctionLanguage{Name: l.Name, Version: l.Version, Installed: l.Path != "", Download: l.Download, Installing: l.Installing}
		}),
	}, err)
}

func (s *server) handleSaveFunction(w http.ResponseWriter, r *http.Request) {
	var req client.FunctionDraft
	if !decode(w, r, &req, client.MaxFunctionBytes) {
		return
	}
	e, err := s.hub.SaveFunction(r.Context(), r.PathValue("name"), toolbox.Draft{
		Description: req.Description, Unread: req.Unread,
		Function: functions.Function{Language: req.Language, Source: req.Source, Outside: req.Outside, Examples: wireList(req.Examples, exampleOf)},
	})
	s.respondFunction(w, e, err)
}

func (s *server) respondFunction(w http.ResponseWriter, e toolbox.Entry, err error) {
	if err != nil {
		respond(w, nil, err)
		return
	}
	set, err := s.hub.SecretNames()
	respond(w, wireFunction(e, set), err)
}

func (s *server) handleDiscardFunction(w http.ResponseWriter, r *http.Request) {
	if !decode(w, r, &struct{}{}, client.MaxFunctionBytes) {
		return
	}
	err := s.hub.DiscardFunction(r.Context(), r.PathValue("name"))
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}

func (s *server) handleCheckFunction(w http.ResponseWriter, r *http.Request) {
	if !decode(w, r, &struct{}{}, client.MaxFunctionBytes) {
		return
	}
	e, report, err := s.hub.CheckFunction(r.Context(), r.PathValue("name"))
	if err != nil {
		respond(w, nil, err)
		return
	}
	set, err := s.hub.SecretNames()
	respond(w, client.FunctionCheck{
		Function: wireFunction(e, set), Passed: report.Passes(), Problems: list(report.Problems, wireFunctionProblem),
		Examples: list(report.Examples, func(result tools.ExampleResult) client.FunctionResult {
			wire := client.FunctionResult{
				Passed: result.Passed, Skipped: result.Skipped, Outcome: wireOutcome(result.Outcome),
				Wrong: wireList(result.Wrong, func(m functions.Mismatch) client.FunctionMismatch { return client.FunctionMismatch(m) }),
			}
			if result.Invalid != nil {
				wire.Invalid = result.Invalid.Error()
			}
			if wrong, ok := errors.AsType[*functions.ExampleError](result.Invalid); ok {
				wire.Reason, wire.Field = wrong.Code, wrong.Field
			}
			return wire
		}),
	}, err)
}

func (s *server) handleTryFunction(w http.ResponseWriter, r *http.Request) {
	var req client.TryFunctionRequest
	if !decode(w, r, &req, client.MaxFunctionBytes) {
		return
	}
	outcome, err := s.hub.TryFunction(r.Context(), r.PathValue("name"), req.Input)
	respond(w, wireOutcome(outcome), err)
}

func (s *server) handlePublishFunction(w http.ResponseWriter, r *http.Request) {
	var req client.PublishFunctionRequest
	if !decode(w, r, &req, client.MaxFunctionBytes) {
		return
	}
	value, err := s.hub.PublishFunction(r.Context(), r.PathValue("name"), req.Confirm)
	respond(w, wireRevision(value), err)
}

// handleInstallLanguage goes on when the window that asked for it closes.
func (s *server) handleInstallLanguage(w http.ResponseWriter, r *http.Request) {
	if !decode(w, r, &struct{}{}, client.MaxFunctionBytes) {
		return
	}
	err := s.hub.InstallLanguage(context.WithoutCancel(r.Context()), r.PathValue("name"))
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}

// list is wireList with an empty list in the place of none.
func list[Record, Wire any](values []Record, convert func(Record) Wire) []Wire {
	if values == nil {
		return []Wire{}
	}
	return wireList(values, convert)
}

func wireFunction(e toolbox.Entry, set []string) client.Function {
	field := func(f functions.Field) client.FunctionField { return client.FunctionField(f) }
	return client.Function{
		Name: e.Name, Draft: e.Drafted, Published: e.Published,
		FunctionDraft: client.FunctionDraft{
			Description: e.Description, Language: e.Language, Source: e.Source, Outside: e.Outside, Unread: e.Unread, Examples: list(e.Examples, wireExample),
		},
		Inputs: list(e.Described.Inputs, field), Outputs: list(e.Described.Outputs, field),
		Keys: list(e.Described.Keys, func(name string) client.FunctionKey {
			secret := functions.SecretOf(name)
			return client.FunctionKey{Name: name, Secret: secret, Set: slices.Contains(set, secret)}
		}),
		Network: e.Described.Network, Rehearsable: e.Described.Rehearsable, Problems: list(e.Problems, wireFunctionProblem),
	}
}

func wireFunctionProblem(p functions.Problem) client.FunctionProblem {
	return client.FunctionProblem(p)
}

func wireOutcome(o functions.Outcome) client.FunctionOutcome {
	return client.FunctionOutcome{Output: o.Output, Error: o.Error, Late: o.Late, Log: o.Log, Sent: wireList(o.Sent, func(s functions.Sent) client.FunctionSent { return client.FunctionSent(s) })}
}

func wireExample(e functions.Example) client.FunctionExample {
	wire := client.FunctionExample{Input: e.Input, Fails: e.Fails, Error: e.Error, Answer: (*client.FunctionAnswer)(e.Answer)}
	for name, expect := range e.Output {
		if wire.Output == nil {
			wire.Output = make(map[string]client.FunctionExpect, len(e.Output))
		}
		wire.Output[name] = client.FunctionExpect(expect)
	}
	return wire
}

func exampleOf(wire client.FunctionExample) functions.Example {
	e := functions.Example{Input: wire.Input, Fails: wire.Fails, Error: wire.Error, Answer: (*functions.Answer)(wire.Answer)}
	for name, expect := range wire.Output {
		if e.Output == nil {
			e.Output = make(map[string]functions.Expect, len(wire.Output))
		}
		e.Output[name] = functions.Expect(expect)
	}
	return e
}
