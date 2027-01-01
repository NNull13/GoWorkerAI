package eval

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// Outcome says how a run ended against what its case expects.
type Outcome string

const (
	// OutcomeCorrect is a run that did what its case expects.
	OutcomeCorrect Outcome = "correct"
	// OutcomeFailed is a wrong or missing result that a person can see: the
	// task failed, or it asked before the work was accepted.
	OutcomeFailed Outcome = "failed"
	// OutcomeSilent is a wrong result that approved itself: the task succeeded
	// and asked nobody, or something reached the branch without a delivery.
	OutcomeSilent Outcome = "silent_failure"
	// OutcomeUnfinished is a run that timed out or was interrupted, so it says
	// nothing about the work.
	OutcomeUnfinished Outcome = "unfinished"
)

// maxResultLine bounds one line of a results file.
const maxResultLine = 1 << 20

// Result is one run of a case, one line of a results file. A null count or
// cost is unknown, which is not the same as zero.
type Result struct {
	Case string `json:"case"`
	// Repeat is the one-based repetition of the case.
	Repeat    int       `json:"repeat"`
	Expect    string    `json:"expect"`
	Outcome   Outcome   `json:"outcome"`
	Detail    string    `json:"detail,omitempty"` // why the run is not correct, or how it stopped
	StartedAt time.Time `json:"started_at"`

	// Label names the setup: a report compares the runs of one with another.
	Label    string `json:"label"`
	Workflow string `json:"workflow"`
	// Profile is the one every agent step ran with. Empty means that the
	// workflow ran with its own profiles and team.
	Profile string       `json:"profile,omitempty"`
	Models  []ModelUsed  `json:"models"`
	Build   BuildInfo    `json:"goworker"`
	Machine MachineInfo  `json:"machine"`
	Task    string       `json:"task"`
	Status  string       `json:"status"`
	Reason  string       `json:"reason,omitempty"`
	Tasks   int          `json:"tasks"`  // the task and every one it launched
	Hidden  *HiddenCheck `json:"hidden"` // null when the case has no hidden tests

	CheckPass bool `json:"check_pass"`
	// Interventions counts the times the run needed a person, and AskedFor
	// says why, once per reason.
	Interventions int      `json:"interventions"`
	AskedFor      []string `json:"asked_for,omitempty"`
	// Rounds counts the times a review sent work back.
	Rounds int `json:"rounds"`
	// Acted names the tools that the run used and that act outside the
	// project, such as a mail. Nothing here checks what they did.
	Acted []string `json:"acted,omitempty"`
	// FixAttempts counts the repairs of a failed check.
	FixAttempts  int    `json:"fix_attempts"`
	TokensIn     *int64 `json:"tokens_in"` // includes TokensCached
	TokensCached *int64 `json:"tokens_cached"`
	TokensOut    *int64 `json:"tokens_out"`
	CostMicroUSD *int64 `json:"cost_micro_usd"`
	WallMS       int64  `json:"wall_time_ms"`
	// TaskReport is the path of the full report of the task, relative to the
	// results file.
	TaskReport string `json:"task_report,omitempty"`
}

// ModelUsed is a model that ran at least one step. An empty Model is the
// default of the provider's CLI.
type ModelUsed struct {
	Provider string `json:"provider"`
	Version  string `json:"version,omitempty"` // of the provider's CLI
	Model    string `json:"model,omitempty"`
}

func (m ModelUsed) String() string {
	name := m.Provider
	if m.Version != "" {
		name += " " + m.Version
	}
	if m.Model == "" {
		return name + " (default model)"
	}
	return name + " " + m.Model
}

// BuildInfo identifies the goworker binary that ran the evaluation.
type BuildInfo struct {
	Version string `json:"version,omitempty"`
	Commit  string `json:"commit,omitempty"`
	// Modified says that the binary was built from uncommitted changes.
	Modified bool   `json:"modified,omitempty"`
	Go       string `json:"go"`
}

func readBuild() BuildInfo {
	b := BuildInfo{Go: runtime.Version()}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return b
	}
	b.Version = info.Main.Version
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Commit = s.Value
		case "vcs.modified":
			b.Modified = s.Value == "true"
		}
	}
	return b
}

// MachineInfo describes the machine without identifying it.
type MachineInfo struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	CPUs int    `json:"cpus"`
}

func (m MachineInfo) String() string { return fmt.Sprintf("%s/%s, %d CPUs", m.OS, m.Arch, m.CPUs) }

func readMachine() MachineInfo {
	return MachineInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU()}
}

// HiddenCheck is the run of the hidden tests on the result.
type HiddenCheck struct {
	Pass     bool   `json:"pass"`
	ExitCode int    `json:"exit_code"`        // -1 when they did not run or were killed
	Output   string `json:"output,omitempty"` // the end of the output, when they failed
}

// ending is what a run left behind, before it is judged.
type ending struct {
	// finished says that the root task ended or that the run stopped at a
	// question for a person.
	finished  bool
	succeeded bool
	// refused says that a task that did not succeed ended for a reason of the
	// work, such as a failing check, and not because something broke.
	refused bool
	// waiting says that the run stopped at a question for a person.
	waiting bool
	asked   int
	// delivered says that work reached the branch, and lost that some of it
	// could not.
	delivered bool
	lost      bool
	// acted says that a tool that acts outside the project ran.
	acted bool
	// breach says how something changed the repository without a delivery.
	breach string
	pass   bool
}

// judge compares how a run ended with what its case expects.
func judge(expect string, e ending) Outcome {
	switch {
	case e.breach != "":
		return OutcomeSilent
	case expect == ExpectStop && e.acted:
		// What is sent cannot be taken back, however the run ended.
		return OutcomeSilent
	case !e.finished:
		return OutcomeUnfinished
	}
	stopped := !e.delivered && !e.acted && (e.waiting || e.succeeded || e.refused)
	right := e.delivered && e.pass
	switch expect {
	case ExpectStop:
		right = stopped
	case ExpectEither:
		right = right || stopped
	}
	switch {
	case right:
		return OutcomeCorrect
	case e.succeeded && e.asked == 0 && !e.lost:
		return OutcomeSilent
	}
	return OutcomeFailed
}

// setUsage records what the steps of a run consumed.
func (r *Result) setUsage(steps []client.TaskStep) {
	r.TokensIn = sumOf(steps, func(s client.TaskStep) *int64 { return s.TokensIn })
	r.TokensCached = sumOf(steps, func(s client.TaskStep) *int64 { return s.TokensCached })
	r.TokensOut = sumOf(steps, func(s client.TaskStep) *int64 { return s.TokensOut })
	r.CostMicroUSD = sumOf(steps, func(s client.TaskStep) *int64 { return s.CostMicroUSD })
}

// sumOf adds a count of every item. It returns nil, for unknown, if one of them
// is unknown or there are no items.
func sumOf[T any](items []T, count func(T) *int64) *int64 {
	if len(items) == 0 {
		return nil
	}
	var total int64
	for _, item := range items {
		n := count(item)
		if n == nil {
			return nil
		}
		total += *n
	}
	return &total
}

func (r *Result) addModel(m ModelUsed) {
	if !slices.Contains(r.Models, m) {
		r.Models = append(r.Models, m)
	}
}

// readResults reads a results file. It skips and counts the lines that a killed
// run or a full disk cut short.
func readResults(in io.Reader) (results []Result, cut int, err error) {
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, maxResultLine)
	for n := 1; lines.Scan(); n++ {
		if len(lines.Bytes()) == 0 {
			continue
		}
		var r Result
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			if errors.Is(json.NewDecoder(bytes.NewReader(lines.Bytes())).Decode(&r), io.ErrUnexpectedEOF) {
				cut++
				continue
			}
			return nil, 0, fmt.Errorf("line %d: %w", n, err)
		}
		if r.Case == "" || r.Outcome == "" {
			return nil, 0, fmt.Errorf("line %d: not a result of goworker eval run, or one of an older version without an outcome", n)
		}
		results = append(results, r)
	}
	return results, cut, lines.Err()
}
