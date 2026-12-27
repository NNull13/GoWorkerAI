package workflows

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
)

const (
	// ElsePath names the last path of every decision, which it takes when the
	// rules of no other one are met.
	ElsePath = "else"

	// MaxPaths bounds the paths of a decision, ElsePath aside.
	MaxPaths = 10
	// MaxDecisionDepth bounds how many decisions can hold each other.
	MaxDecisionDepth = 2

	// InputField starts the name of a rule field that reads a task input. Other
	// fields read STEP.FIELD, a field of an earlier step's handoff, or FilesField.
	InputField = "input."
	// FilesField names the files that the task has changed so far.
	FilesField = "files"

	// maxReadingBytes bounds the value that a Reading repeats.
	maxReadingBytes = 200
)

// Decision chooses, without an agent, which of its paths a task takes. The
// steps of a path follow the decision in Workflow.Steps, path by path, and name
// it in Step.In. The steps after those run whatever the path, unless it finishes
// the task.
type Decision struct {
	// Paths are read in order, and the first one whose rules are met is taken.
	// The last one is ElsePath.
	Paths []Path
	// Unknown is the path to take when a missing value leaves the choice open.
	// Empty means that a person chooses.
	Unknown string
}

// Path is one way out of a decision.
type Path struct {
	Name string
	// Label is how a person reads the path. It grants nothing, so Authority
	// ignores it.
	Label string
	Rules rules.Set
	// Finish ends the task after the steps of the path.
	Finish bool
}

// Branch is a path of a decision, by the ID of the decision step. The zero
// Branch holds the steps outside every decision.
type Branch struct{ Decision, Path string }

// Taken holds the path that a task took at each decision, by the ID of the
// decision step. A decision is taken once: later rounds keep its path.
type Taken map[string]string

// Path returns the path with the given name.
func (d Decision) Path(name string) (Path, bool) {
	i := slices.IndexFunc(d.Paths, func(p Path) bool { return p.Name == name })
	if i < 0 {
		return Path{}, false
	}
	return d.Paths[i], true
}

// Reads reports whether a rule of the decision reads the field.
func (d Decision) Reads(field string) bool {
	return slices.ContainsFunc(d.Paths, func(p Path) bool { return p.Rules.Reads(field) })
}

// Ruling is what a decision makes of the values it reads. JSON tags define the
// data of the events that record it.
type Ruling struct {
	// Path is the path to take. It is empty when a person has to choose.
	Path string `json:"path,omitempty"`
	// Missing names the fields without a value that left the choice open.
	Missing []string `json:"missing,omitempty"`
	// Readings are the rules read, in order, until one path was taken.
	Readings []Reading `json:"readings,omitempty"`
}

// Reading is a rule of a path with the value that it found.
type Reading struct {
	Path string `json:"path"`
	rules.Rule
	// Got is the start of the value. It is nil when there was none.
	Got *string `json:"got,omitempty"`
	Met string  `json:"met"`
}

// Values of Reading.Met.
const (
	ReadingYes     = "yes"
	ReadingNo      = "no"
	ReadingUnknown = "unknown"
)

// Try rules on values that a person writes, by the name of their field: a text, a
// number, true or false, or a list of texts. Null is a missing value, like a
// field that is not there. It fails on a field that no rule reads.
func (d Decision) Try(values map[string]json.RawMessage) (Ruling, error) {
	read := map[string]any{}
	for _, field := range slices.Sorted(maps.Keys(values)) {
		if !d.Reads(field) {
			return Ruling{}, fmt.Errorf("no rule reads the field %q", field)
		}
		decoder := json.NewDecoder(bytes.NewReader(values[field]))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return Ruling{}, fmt.Errorf("field %q: %w", field, err)
		}
		if list, ok := value.([]any); ok {
			texts := make([]string, len(list))
			for i, item := range list {
				if texts[i], ok = item.(string); !ok {
					return Ruling{}, fmt.Errorf("field %q: a list holds only texts", field)
				}
			}
			value = texts
		}
		if _, ok := value.(map[string]any); ok {
			return Ruling{}, fmt.Errorf("field %q: an object is no value", field)
		}
		read[field] = value
	}
	return d.Rule(read), nil
}

// Rule reads the paths in order and takes the first one that is met. It never
// guesses: at a path that a missing value leaves open it stops, without trying
// the later ones, and takes the path of Unknown or leaves the choice to a person.
func (d Decision) Rule(values map[string]any) Ruling {
	var ruling Ruling
	for _, path := range d.Paths {
		for _, rule := range path.Rules.Rules {
			reading := Reading{Path: path.Name, Rule: rule, Got: readingText(values[rule.Field]), Met: ReadingNo}
			switch rule.Answer(values[rule.Field]) {
			case rules.Yes:
				reading.Met = ReadingYes
			case rules.Unknown:
				reading.Met = ReadingUnknown
			}
			ruling.Readings = append(ruling.Readings, reading)
		}
		switch path.Rules.Answer(values) {
		case rules.Yes:
			ruling.Path = path.Name
			return ruling
		case rules.Unknown:
			for _, reading := range ruling.Readings {
				if reading.Path == path.Name && reading.Met == ReadingUnknown && !slices.Contains(ruling.Missing, reading.Field) {
					ruling.Missing = append(ruling.Missing, reading.Field)
				}
			}
			ruling.Path = d.Unknown
			return ruling
		}
	}
	return ruling
}

// readingText returns the start of a value as a person reads it, or nil when
// there is no value.
func readingText(value any) *string {
	var text string
	switch value := value.(type) {
	case nil:
		return nil
	case string:
		text = value
	case []string:
		text = strings.Join(value, ", ")
	default:
		data, _ := json.Marshal(value)
		text = string(data)
	}
	if len(text) > maxReadingBytes {
		text = strings.ToValidUTF8(text[:maxReadingBytes], "") + "…"
	}
	return &text
}

// Values collects what the rules of the decision read: the task inputs, the
// handoffs of earlier steps, and the changed files. A field without a value has
// no entry, which is not the same as an empty text or list. Files are nil when
// nobody could read them.
func (d Decision) Values(inputs json.RawMessage, evidence map[string]StepEvidence, files []string) map[string]any {
	objects := map[string]map[string]any{}
	object := func(key string, data func() string) map[string]any {
		if _, read := objects[key]; !read {
			decoder := json.NewDecoder(strings.NewReader(data()))
			decoder.UseNumber()
			var fields map[string]any
			if decoder.Decode(&fields) != nil {
				fields = nil
			}
			objects[key] = fields
		}
		return objects[key]
	}
	values := map[string]any{}
	for _, path := range d.Paths {
		for _, rule := range path.Rules.Rules {
			var value any
			if input, ok := strings.CutPrefix(rule.Field, InputField); ok {
				value = object(InputField, func() string { return string(bytes.TrimSpace(inputs)) })[input]
			} else if step, name, ok := CutStepField(rule.Field); ok {
				if e := evidence[step]; e.Handoff {
					value = object(step, func() string { return e.Output })[name]
				}
			} else if rule.Field == FilesField && files != nil {
				value = files
			}
			if value != nil {
				values[rule.Field] = value
			}
		}
	}
	return values
}

// CutStepField splits STEP.FIELD at its last dot, since the ID of a step may
// have dots. A handoff field with a dot in its name cannot be read.
func CutStepField(field string) (step, name string, ok bool) {
	step, name, ok = strings.CutLast(field, ".")
	if !ok {
		return "", "", false
	}
	return step, name, true
}

// Route says whether a task runs a step.
type Route int

const (
	// RouteOpen says that it depends on a decision the task has not taken.
	RouteOpen Route = iota
	// RouteRuns says that the step is on the way of the task.
	RouteRuns
	// RouteSkips says that the task took another path, or one that finishes
	// before the step, or that its project leaves the step out.
	RouteSkips
)

// Route returns whether a task that took the given paths runs the step at
// position i.
func (w Workflow) Route(i int, taken Taken) Route {
	if w.Steps[i].Omitted {
		return RouteSkips
	}
	route := RouteRuns
	for in := w.Steps[i].In; in != (Branch{}); in = w.around(in) {
		switch taken[in.Decision] {
		case in.Path:
		case "":
			route = RouteOpen
		default:
			return RouteSkips
		}
	}
	for _, step := range w.Steps[:i] {
		if step.Decision == nil {
			continue
		}
		if path, ok := step.Decision.Path(taken[step.ID]); ok && path.Finish && !w.within(i, Branch{step.ID, path.Name}) {
			return RouteSkips
		}
	}
	return route
}

// around returns the branch that holds the decision of in.
func (w Workflow) around(in Branch) Branch {
	step, _, _ := w.Step(in.Decision)
	return step.In
}

// within reports whether the step at position i is in the branch, or in one
// that the branch holds.
func (w Workflow) within(i int, branch Branch) bool {
	for in := w.Steps[i].In; in != (Branch{}); in = w.around(in) {
		if in == branch {
			return true
		}
	}
	return branch == Branch{}
}

// TaskWorkflow returns a workflow as the tasks of a project run it: a project
// without a check command leaves out the check steps, so nothing passes a check
// that did not run.
func (c Catalog) TaskWorkflow(project, workflow string) Workflow {
	w, _ := c.FindWorkflow(workflow)
	if len(c.Projects[project].Check.Argv) > 0 {
		return w
	}
	w.Steps = slices.Clone(w.Steps)
	for i := range w.Steps {
		w.Steps[i].Omitted = w.Steps[i].Kind == StepCheck
	}
	return w
}

// Decides reports whether the workflow has a decision.
func (w Workflow) Decides() bool {
	return slices.ContainsFunc(w.Steps, func(s Step) bool { return s.Decision != nil })
}

// passes reports whether some task that takes the branch goes on below its
// decision instead of ending inside.
func (w Workflow) passes(branch Branch) bool {
	decision, _, _ := w.Step(branch.Decision)
	if path, _ := decision.Decision.Path(branch.Path); path.Finish {
		return false
	}
	return !slices.ContainsFunc(w.Steps, func(s Step) bool {
		return s.In == branch && s.Decision != nil &&
			!slices.ContainsFunc(s.Decision.Paths, func(p Path) bool { return w.passes(Branch{s.ID, p.Name}) })
	})
}

// RunsBefore reports whether every task that runs the step at position later
// has run the one at position earlier.
func (w Workflow) RunsBefore(earlier, later int) bool {
	if earlier >= later {
		return false
	}
	for in := w.Steps[earlier].In; !w.within(later, in); in = w.around(in) {
		// Below the decision, only tasks that took no other path get there.
		decision, _, _ := w.Step(in.Decision)
		for _, other := range decision.Decision.Paths {
			if branch := (Branch{in.Decision, other.Name}); branch != in && w.passes(branch) || w.within(later, branch) {
				return false
			}
		}
	}
	return true
}

// CanPrecede reports whether some task runs the step at position earlier and
// then the one at position later.
func (w Workflow) CanPrecede(earlier, later int) bool {
	if earlier >= later {
		return false
	}
	for in := w.Steps[earlier].In; !w.within(later, in); in = w.around(in) {
		decision, _, _ := w.Step(in.Decision)
		if !w.passes(in) || slices.ContainsFunc(decision.Decision.Paths, func(p Path) bool { return w.within(later, Branch{in.Decision, p.Name}) }) {
			return false
		}
	}
	return true
}

// Reachable reports whether some task runs the step at position i. None does
// when every path of a decision before it finishes the task.
func (w Workflow) Reachable(i int) bool {
	return !slices.ContainsFunc(w.Steps[:i], func(s Step) bool {
		if s.Decision == nil || !w.within(i, s.In) {
			return false
		}
		return !slices.ContainsFunc(s.Decision.Paths, func(p Path) bool {
			branch := Branch{s.ID, p.Name}
			return w.within(i, branch) || w.passes(branch)
		})
	})
}

// Cover says on which ways from a point to the end of the task a kind of step
// still comes.
type Cover struct{ Every, Some bool }

// Covers returns, for each position, on which ways after it a step comes that
// covers accepts, and the same for the whole workflow. It reads the steps once,
// from the end: a path starts from the cover below its decision, or from none
// when it finishes the task, and a decision covers what comes before it only
// where all its paths do.
func (w Workflow) Covers(covers func(Step) bool) (after []Cover, whole Cover) {
	after = make([]Cover, len(w.Steps))
	// open holds the cover at the first step read so far of each branch.
	open := map[Branch]Cover{{}: {}}
	var at func(Branch) Cover
	at = func(branch Branch) Cover {
		cover, read := open[branch]
		if !read {
			decision, _, _ := w.Step(branch.Decision)
			if path, _ := decision.Decision.Path(branch.Path); !path.Finish {
				cover = at(decision.In)
			}
			open[branch] = cover
		}
		return cover
	}
	for i, step := range slices.Backward(w.Steps) {
		after[i] = at(step.In)
		switch {
		case step.Decision != nil:
			cover := Cover{Every: true}
			for _, path := range step.Decision.Paths {
				way := at(Branch{step.ID, path.Name})
				cover.Every, cover.Some = cover.Every && way.Every, cover.Some || way.Some
			}
			after[i], open[step.In] = cover, cover
		case covers(step):
			open[step.In] = Cover{Every: true, Some: true}
		}
	}
	return after, open[Branch{}]
}

// Continues reports whether next can go on with a task that took the given
// paths and whose next step is at position done: the steps before it are the
// same ones in the same places, with the same ones left out, and the decisions
// it took are the same.
func (w Workflow) Continues(next Workflow, taken Taken, done int) bool {
	done = min(done, len(w.Steps))
	if len(next.Steps) < done {
		return false
	}
	for i, step := range w.Steps {
		_, decided := taken[step.ID]
		if i >= done && !decided {
			continue
		}
		other, at, ok := next.Step(step.ID)
		if !ok || i < done && (at != i || step.Omitted != other.Omitted) || step.In != other.In || !sameDecision(step.Decision, other.Decision) {
			return false
		}
	}
	return true
}

func sameDecision(a, b *Decision) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, errX := json.Marshal(a.Canonical())
	y, errY := json.Marshal(b.Canonical())
	return errX == nil && errY == nil && string(x) == string(y)
}

// Canonical returns the canonical fields of a decision. Labels stay out.
func (d Decision) Canonical() any {
	// JSON tags define the canonical bytes of a decision; changing them changes the workflow authority hash.
	type path struct {
		Name   string       `json:"name"`
		Match  string       `json:"match"`
		Rules  []rules.Rule `json:"rules,omitempty"`
		Finish bool         `json:"finish,omitempty"`
	}
	value := struct {
		Paths   []path `json:"paths"`
		Unknown string `json:"unknown,omitempty"`
	}{Unknown: d.Unknown}
	for _, p := range d.Paths {
		match := p.Rules.Match
		if match == "" {
			match = rules.MatchAll
		}
		value.Paths = append(value.Paths, path{p.Name, match, p.Rules.Rules, p.Finish})
	}
	return value
}
