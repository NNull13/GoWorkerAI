// Package toolbox keeps the drafts of the tools that a person writes, and checks
// them before they are part of the configuration.
package toolbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	maxDrafts = 100
	// tryTimeout bounds a real try.
	tryTimeout = time.Minute
)

var functionName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// Draft is a function that is not in the configuration, or not like this yet.
type Draft struct {
	Description string `json:"description,omitempty"`
	functions.Function
	// Unread says that the code came from a file, and nobody said that they read
	// it. It does not run until somebody does.
	Unread bool `json:"unread,omitempty"`
}

// Entry is a function that a person can edit: its draft, or what is published.
type Entry struct {
	Name string
	Draft
	// Drafted says that this is a draft, and Published that the configuration has
	// a function with this name. With both, the draft has changes that are not on.
	Drafted, Published bool
	Described          functions.Description
	Problems           []functions.Problem
}

// Toolbox keeps the drafts below the state directory.
type Toolbox struct {
	Files    statedir.Dir
	Catalogs *catalogs.Catalogs
	// Workshop runs the code. Without it nothing is checked.
	Workshop tools.Workshop

	mu sync.Mutex
}

func (t *Toolbox) drafts() string { return filepath.Join(t.Files.Tools(), "drafts") }

func (t *Toolbox) path(name string) string { return filepath.Join(t.drafts(), name+".json") }

func invalid(format string, args ...any) error {
	return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf(format, args...)}
}

// Functions lists the functions, with a draft in the place of what it changes.
func (t *Toolbox) Functions(ctx context.Context) ([]Entry, error) {
	published, err := t.published(ctx)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	names, err := t.names()
	if err != nil {
		return nil, err
	}
	list := make([]Entry, 0, len(names)+len(published))
	for _, name := range names {
		draft, err := t.read(name)
		if err != nil {
			log.Printf("read the draft of the tool %s: %v", name, err)
			continue
		}
		_, on := published[name]
		list = append(list, entry(name, draft, true, on))
		delete(published, name)
	}
	for name, tool := range published {
		list = append(list, entry(name, draftOf(tool), false, true))
	}
	slices.SortFunc(list, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

func entry(name string, draft Draft, drafted, published bool) Entry {
	e := Entry{Name: name, Draft: draft, Drafted: drafted, Published: published}
	e.Described, e.Problems = functions.Describe(draft.Language, draft.Source)
	return e
}

func draftOf(tool workflows.Tool) Draft {
	return Draft{Description: tool.Description, Function: functions.Function{Language: tool.Language, Source: tool.Source, Outside: tool.Outside, Examples: tool.Examples}}
}

func (t *Toolbox) names() ([]string, error) {
	files, err := os.ReadDir(t.drafts())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var names []string
	for _, file := range files {
		if name, ok := strings.CutSuffix(file.Name(), ".json"); ok && functionName.MatchString(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

func (t *Toolbox) read(name string) (Draft, error) {
	data, err := os.ReadFile(t.path(name))
	if err != nil {
		return Draft{}, err
	}
	var draft Draft
	err = json.Unmarshal(data, &draft)
	return draft, err
}

// published returns the functions of the configuration, and none without one.
func (t *Toolbox) published(ctx context.Context) (map[string]workflows.Tool, error) {
	cat, err := t.Catalogs.ActiveCatalog(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	list := make(map[string]workflows.Tool)
	for _, tool := range cat.Tools {
		if tool.Kind == "code" {
			list[tool.Name] = tool
		}
	}
	return list, nil
}

// Function returns one function: its draft, or what is published.
func (t *Toolbox) Function(ctx context.Context, name string) (Entry, error) {
	published, err := t.published(ctx)
	if err != nil {
		return Entry{}, err
	}
	tool, on := published[name]
	if functionName.MatchString(name) {
		t.mu.Lock()
		defer t.mu.Unlock()
		draft, err := t.read(name)
		if err == nil {
			return entry(name, draft, true, on), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return Entry{}, err
		}
	}
	if !on {
		return Entry{}, storage.Describe(storage.ErrNotFound, "there is no tool %s", name)
	}
	return entry(name, draftOf(tool), false, true), nil
}

// SaveFunction keeps a draft, which can be half written. A draft that says the
// same as what is published goes away.
func (t *Toolbox) SaveFunction(ctx context.Context, name string, draft Draft) (Entry, error) {
	switch {
	case !functionName.MatchString(name):
		return Entry{}, invalid("the name of a tool starts with a letter and has only lowercase letters, digits and _, up to 48")
	case draft.Language != functions.Go && draft.Language != functions.Python:
		return Entry{}, invalid("the language must be %s or %s", functions.Go, functions.Python)
	case len(draft.Source) > functions.MaxSource:
		return Entry{}, invalid("the code is longer than %d KiB", functions.MaxSource>>10)
	case len(draft.Examples) > functions.MaxExamples:
		return Entry{}, invalid("a tool has %d examples at most", functions.MaxExamples)
	}
	cat, err := t.Catalogs.ActiveCatalog(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Entry{}, err
	}
	on := false
	for _, tool := range cat.Tools {
		if tool.Name != name {
			continue
		}
		if tool.Kind != "code" {
			return Entry{}, invalid("there is already a connection with the name %s", name)
		}
		if on = true; !draft.Unread && same(draft, draftOf(tool)) {
			return entry(name, draft, false, true), t.DiscardFunction(ctx, name)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	names, err := t.names()
	if err != nil {
		return Entry{}, err
	}
	if len(names) >= maxDrafts && !slices.Contains(names, name) {
		return Entry{}, invalid("there are already %d drafts: turn one on, or delete it", maxDrafts)
	}
	if err := os.MkdirAll(t.drafts(), 0o700); err != nil {
		return Entry{}, err
	}
	data, err := json.Marshal(draft)
	if err != nil {
		return Entry{}, err
	}
	return entry(name, draft, true, on), statedir.WriteFile(t.path(name), data)
}

func same(a, b Draft) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errors.Join(errLeft, errRight) == nil && string(left) == string(right)
}

// KeepFunctions keeps as drafts the functions that next no longer has, so that taking
// a tool out loses neither its code nor its keys.
func (t *Toolbox) KeepFunctions(prior, next workflows.Catalog) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, tool := range prior.Tools {
		if tool.Kind != "code" || slices.ContainsFunc(next.Tools, func(other workflows.Tool) bool { return other.Name == tool.Name }) {
			continue
		}
		if _, err := os.Stat(t.path(tool.Name)); err == nil {
			continue
		}
		data, err := json.Marshal(draftOf(tool))
		if err == nil {
			err = os.MkdirAll(t.drafts(), 0o700)
		}
		if err == nil {
			err = statedir.WriteFile(t.path(tool.Name), data)
		}
		if err != nil {
			log.Printf("keep the code of the tool %s: %v", tool.Name, err)
		}
	}
}

// DiscardFunction deletes a draft. What is published stays.
func (t *Toolbox) DiscardFunction(_ context.Context, name string) error {
	if !functionName.MatchString(name) {
		return invalid("%q is not the name of a tool", name)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := os.Remove(t.path(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// runnable returns a function that a person may run now.
func (t *Toolbox) runnable(ctx context.Context, name string) (Entry, error) {
	if t.Workshop == nil {
		return Entry{}, errors.New("this daemon cannot run tools made of code")
	}
	e, err := t.Function(ctx, name)
	if err == nil && e.Unread {
		err = invalid("read the code of %s and say so before it runs: it came from a file", name)
	}
	return e, err
}

// CheckFunction puts the code in order, compiles it and runs its examples.
func (t *Toolbox) CheckFunction(ctx context.Context, name string) (Entry, tools.CodeReport, error) {
	e, err := t.runnable(ctx, name)
	if err != nil {
		return Entry{}, tools.CodeReport{}, err
	}
	if source := functions.Format(e.Language, e.Source); source != e.Source && e.Drafted {
		e.Source = source
		if e, err = t.SaveFunction(ctx, name, e.Draft); err != nil {
			return Entry{}, tools.CodeReport{}, err
		}
	}
	report, err := t.Workshop.Check(ctx, e.Function)
	return e, report, expected(err)
}

// expected says which errors are for the person to correct.
func expected(err error) error {
	if errors.Is(err, tools.ErrNoLanguage) || errors.Is(err, tools.ErrInvalidInput) {
		return &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	return err
}

// TryFunction runs a function once for real, with its keys.
func (t *Toolbox) TryFunction(ctx context.Context, name string, input json.RawMessage) (functions.Outcome, error) {
	e, err := t.runnable(ctx, name)
	if err != nil {
		return functions.Outcome{}, err
	}
	if len(e.Problems) > 0 {
		return functions.Outcome{}, invalid("correct the code of %s first", name)
	}
	outcome, err := t.Workshop.Try(ctx, e.Function, input, tryTimeout)
	return outcome, expected(err)
}

// Languages says what this computer can run.
func (t *Toolbox) Languages(ctx context.Context) []tools.Language {
	if t.Workshop == nil {
		return nil
	}
	return t.Workshop.Languages(ctx)
}

// InstallLanguage downloads a language for the daemon alone.
func (t *Toolbox) InstallLanguage(ctx context.Context, name string) error {
	if name != functions.Go {
		return invalid("only %s can be downloaded: install %s on this computer", functions.Go, name)
	}
	if t.Workshop == nil {
		return errors.New("this daemon cannot run tools made of code")
	}
	return t.Workshop.InstallGo(ctx)
}

// VerifyFunctions checks the functions that next adds or changes, whichever way
// they arrive. What is published has always compiled and passed its examples.
func (t *Toolbox) VerifyFunctions(ctx context.Context, prior, next workflows.Catalog) error {
	if t.Workshop == nil {
		return nil
	}
	for _, tool := range next.Tools {
		if tool.Kind != "code" || slices.ContainsFunc(prior.Tools, func(before workflows.Tool) bool { return reflect.DeepEqual(before, tool) }) {
			continue
		}
		report, err := t.Workshop.Check(ctx, draftOf(tool).Function)
		if err == nil && !report.Passes() {
			err = errors.New(failure(report))
		}
		if err != nil {
			return &fault.Error{Kind: fault.ConfigInvalid, Err: fmt.Errorf("tool %s: %w", tool.Name, err)}
		}
	}
	return nil
}

func failure(report tools.CodeReport) string {
	if len(report.Problems) > 0 {
		return fmt.Sprintf("line %d: %s", report.Problems[0].Line, report.Problems[0].Message)
	}
	for i, example := range report.Examples {
		switch {
		case example.Passed || example.Skipped:
		case example.Invalid != nil:
			return fmt.Sprintf("example %d: %s", i+1, example.Invalid)
		case len(example.Wrong) > 0 && example.Wrong[0].Field != "":
			return fmt.Sprintf("example %d: %s came out as %s", i+1, example.Wrong[0].Field, example.Wrong[0].Got)
		case len(example.Wrong) > 0:
			return fmt.Sprintf("example %d: %s", i+1, example.Wrong[0].Got)
		}
	}
	return "it has no example"
}

// DraftSecrets names the secrets that the drafts need, so that they are kept.
func (t *Toolbox) DraftSecrets() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	names, err := t.names()
	if err != nil {
		log.Printf("list the drafts of the tools: %v", err)
	}
	var secrets []string
	for _, name := range names {
		draft, err := t.read(name)
		if err != nil {
			continue
		}
		described, _ := functions.Describe(draft.Language, draft.Source)
		for _, key := range described.Keys {
			secrets = append(secrets, functions.SecretOf(key))
		}
	}
	return secrets
}
