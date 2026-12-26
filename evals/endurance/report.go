//go:build unix

package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// report is what a run did and found.
type report struct {
	StartedAt time.Time `json:"started_at"`
	WorkMS    int64     `json:"duration_ms"`
	Machine   string    `json:"machine"`
	Kills     int       `json:"kills"`
	// KillsWaiting are the ones that came while a task waited for its children.
	KillsWaiting int `json:"kills_waiting"`
	// Jobs were asked for, Tasks is what they took, and Delivered counts the
	// ones whose work is in the branch once. Children were started by a task: a
	// sent one is also a job, and a branch is not.
	Jobs      int            `json:"jobs"`
	Tasks     int            `json:"tasks"`
	Children  int            `json:"children"`
	Delivered int            `json:"delivered"`
	Faults    map[string]int `json:"faults"`

	Approvals       int `json:"approvals"`
	Deduplicated    int `json:"deduplicated"` // submissions repeated after a crash
	Resubmitted     int `json:"resubmitted"`  // after an injected failure
	Recovered       int `json:"recovered"`    // cut by several crashes in a row
	DeliveredByHand int `json:"delivered_by_hand"`
	// StrayBranches counts the task branches that a crash left without a
	// succeeded task. Their work was done again by the replacement.
	StrayBranches int `json:"stray_branches"`
	// ChildBranches have the work of a parallel branch, which its parent joined.
	ChildBranches int `json:"child_branches"`

	MaxMemoryKiB  int      `json:"max_memory_kib"`
	DatabaseBytes int64    `json:"database_bytes"`
	Findings      []string `json:"findings"`
}

func (r *report) find(format string, args ...any) {
	r.Findings = append(r.Findings, fmt.Sprintf(format, args...))
}

func (r *report) countFaults(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		r.Faults[strings.TrimPrefix(filepath.Ext(e.Name()), ".")]++
	}
	return nil
}

func (r *report) print(out io.Writer) {
	fmt.Fprintf(out, "duration   %s\nkills      %d, %d while a task waited for others\njobs       %d, delivered once: %d\ntasks      %d, %d started by another task\n", time.Duration(r.WorkMS)*time.Millisecond, r.Kills, r.KillsWaiting, r.Jobs, r.Delivered, r.Tasks, r.Children)
	for _, fault := range slices.Sorted(maps.Keys(r.Faults)) {
		fmt.Fprintf(out, "fault      %s: %d\n", fault, r.Faults[fault])
	}
	fmt.Fprintf(out, "branches   %d left by a crash before the success was recorded, %d of parallel branches\n", r.StrayBranches, r.ChildBranches)
	fmt.Fprintf(out, "by hand    %d approvals, %d recovered, %d resubmitted, %d repeated submissions, %d deliveries\n", r.Approvals, r.Recovered, r.Resubmitted, r.Deduplicated, r.DeliveredByHand)
	fmt.Fprintf(out, "daemon     %d MiB of memory at most, database of %d KiB\n", r.MaxMemoryKiB>>10, r.DatabaseBytes>>10)
	for _, finding := range r.Findings {
		fmt.Fprintln(out, "FINDING   ", finding)
	}
}
