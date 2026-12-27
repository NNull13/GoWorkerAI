package toolbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/toolbox"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

const team = `{"apiVersion":"goworker/v1","projects":{"app":{"root":"/work/app"}},"profiles":{"dev":{"adapter":"fake"}},
	"workflows":{"fix":{"projects":["app"],"steps":[{"id":"a","type":"agent","profile":"dev"}]}}}`

const double = `package tool

import "os"

type Input struct {
	N int
}

type Output struct {
	N int
}

func Run(in Input) (Output, error) {
	_ = os.Getenv("DOUBLE_KEY")
	return Output{N: in.N * 2}, nil
}
`

// workshop passes every example, unless the code has the word broken.
type workshop struct {
	tools.Workshop
	checked int
}

func (w *workshop) Check(_ context.Context, f functions.Function) (tools.CodeReport, error) {
	w.checked++
	report := tools.CodeReport{}
	for range f.Examples {
		result := tools.ExampleResult{Passed: true}
		if strings.Contains(f.Source, "broken") {
			result = tools.ExampleResult{Wrong: []functions.Mismatch{{Field: "N", Got: "3"}}}
		}
		report.Examples = append(report.Examples, result)
	}
	return report, nil
}

func (*workshop) Try(context.Context, functions.Function, json.RawMessage, time.Duration) (functions.Outcome, error) {
	return functions.Outcome{Log: "ran"}, nil
}

func draft(source string) toolbox.Draft {
	return toolbox.Draft{Description: "Doubles it", Function: functions.Function{Language: functions.Go, Source: source, Examples: []functions.Example{{
		Input: map[string]json.RawMessage{"N": json.RawMessage("1")}, Output: map[string]functions.Expect{"N": {Is: functions.Exactly, Value: json.RawMessage("2")}},
	}}}}
}

func newHub(t *testing.T) (*hub.Hub, *workshop) {
	t.Helper()
	w := &workshop{}
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), StateDir: t.TempDir(), Specs: hubtest.Adapters(), Workshop: w})
	return h, w
}

func only(t *testing.T, h *hub.Hub) toolbox.Entry {
	t.Helper()
	list, err := h.Functions(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("functions = %+v, %v", list, err)
	}
	return list[0]
}

func TestDraftGoesOnAndChanges(t *testing.T) {
	h, w := newHub(t)
	ctx := t.Context()
	if _, err := h.SaveFunction(ctx, "double", draft(double)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.PublishFunction(ctx, "double", false); !isKind(err, fault.NoActiveConfig) {
		t.Fatalf("on without a team: %v", err)
	}
	if err := h.SetSecret(ctx, "double_key", "k"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Publish(ctx, []byte(team), "none", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Secret("double_key"); err != nil {
		t.Errorf("publishing deleted the key of a draft: %v", err)
	}
	if e := only(t, h); !e.Drafted || e.Published || len(e.Described.Inputs) != 1 {
		t.Errorf("draft = %+v", e)
	}
	if _, err := h.PublishFunction(ctx, "double", false); err != nil {
		t.Fatal(err)
	}
	if e := only(t, h); e.Drafted || !e.Published {
		t.Errorf("on = %+v", e)
	}
	if w.checked != 1 {
		t.Errorf("checked %d times", w.checked)
	}

	// A change stays apart until it is on, and one that fails is never on.
	if _, err := h.SaveFunction(ctx, "double", draft(double+"// broken\n")); err != nil {
		t.Fatal(err)
	}
	if e := only(t, h); !e.Drafted || !e.Published {
		t.Errorf("changed = %+v", e)
	}
	if _, err := h.PublishFunction(ctx, "double", true); !isKind(err, fault.ConfigInvalid) || !strings.Contains(err.Error(), "N came out as 3") {
		t.Errorf("a broken change: %v", err)
	}
	// What says the same as the configuration is not a change.
	if e, err := h.SaveFunction(ctx, "double", draft(double)); err != nil || e.Drafted || only(t, h).Drafted {
		t.Errorf("the same = %+v, %v", e, err)
	}
	// Publishing something else does not check it again.
	w.checked = 0
	active, err := h.ActiveCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.VerifyFunctions(ctx, active, active); err != nil || w.checked != 0 {
		t.Errorf("checked %d times, %v", w.checked, err)
	}
}

func isKind(err error, kind fault.ErrorKind) bool {
	known, ok := errors.AsType[*fault.Error](err)
	return ok && known.Kind == kind
}

// Code from a file does not run until a person says that they read it.
func TestUnreadCodeDoesNotRun(t *testing.T) {
	h, w := newHub(t)
	ctx := t.Context()
	if _, err := h.Publish(ctx, []byte(team), "none", true); err != nil {
		t.Fatal(err)
	}
	d := draft(double)
	d.Unread = true
	if _, err := h.SaveFunction(ctx, "double", d); err != nil {
		t.Fatal(err)
	}
	_, _, checked := h.CheckFunction(ctx, "double")
	_, tried := h.TryFunction(ctx, "double", json.RawMessage(`{"N":1}`))
	_, on := h.PublishFunction(ctx, "double", true)
	for name, err := range map[string]error{"check": checked, "try": tried, "on": on} {
		if !isKind(err, fault.InputInvalid) || !strings.Contains(err.Error(), "read the code") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if w.checked != 0 {
		t.Error("the code ran")
	}
}

func TestSaveFunctionRefuses(t *testing.T) {
	h, _ := newHub(t)
	ctx := t.Context()
	mail := strings.Replace(team, `"profiles"`, `"tools":[{"name":"post","kind":"script","argv":["/bin/x"],"input_schema":{"type":"object"},"effect":false}],"profiles"`, 1)
	if _, err := h.Publish(ctx, []byte(mail), "none", true); err != nil {
		t.Fatal(err)
	}
	another := draft(double)
	another.Language = "perl"
	for name, tt := range map[string]struct {
		name  string
		draft toolbox.Draft
	}{
		"a path":           {"../x", draft(double)},
		"capitals":         {"Double", draft(double)},
		"another language": {"double", another},
		"long code":        {"double", draft(strings.Repeat("x", functions.MaxSource+1))},
		"a taken name":     {"post", draft(double)},
	} {
		if _, err := h.SaveFunction(ctx, tt.name, tt.draft); !isKind(err, fault.InputInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := h.DiscardFunction(ctx, "../x"); !isKind(err, fault.InputInvalid) {
		t.Errorf("discard a path: %v", err)
	}
	if _, err := h.TryFunction(ctx, "absent", nil); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("try an absent one: %v", err)
	}
}

func TestCheckFunctionPutsTheCodeInOrder(t *testing.T) {
	h, _ := newHub(t)
	ctx := t.Context()
	if _, err := h.SaveFunction(ctx, "double", draft(strings.Replace(double, "\tN int", "N     int", 1))); err != nil {
		t.Fatal(err)
	}
	e, report, err := h.CheckFunction(ctx, "double")
	if err != nil || !report.Passes() || e.Source != double || only(t, h).Source != double {
		t.Errorf("checked = %+v, %+v, %v", e, report, err)
	}
	if err := h.DiscardFunction(ctx, "double"); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(h.Toolbox.Files.Tools() + "/drafts"); err != nil || len(entries) != 0 {
		t.Errorf("left %v, %v", entries, err)
	}
}

// Taking a tool out of the configuration loses neither its code nor its key.
func TestTakenOutToolStaysAsADraft(t *testing.T) {
	h, _ := newHub(t)
	ctx := t.Context()
	if _, err := h.Publish(ctx, []byte(team), "none", true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SaveFunction(ctx, "double", draft(double)); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSecret(ctx, "double_key", "k"); err != nil {
		t.Fatal(err)
	}
	active, err := h.PublishFunction(ctx, "double", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Publish(ctx, []byte(team), active.ID, true); err != nil {
		t.Fatal(err)
	}
	if e := only(t, h); !e.Drafted || e.Published || e.Source != double {
		t.Errorf("taken out = %+v", e)
	}
	if _, err := h.Secret("double_key"); err != nil {
		t.Errorf("its key is gone: %v", err)
	}
	if err := h.DiscardFunction(ctx, "double"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Secret("double_key"); err == nil {
		t.Error("the key of a deleted tool stays")
	}
}
