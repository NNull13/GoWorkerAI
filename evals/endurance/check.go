//go:build unix

package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	_ "modernc.org/sqlite" // the driver of the state database

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// checkDaemon looks for what the run may have left in the daemon: open tasks,
// taken slots, holds, and tasks that no job asked for.
func (o *operator) checkDaemon(ctx context.Context) error {
	hub, err := o.client.Hub(ctx)
	if err != nil {
		return err
	}
	if len(hub.ActiveTasks) > 0 || hub.Queued > 0 || hub.Paused || len(hub.Held) > 0 {
		o.report.find("the daemon is not idle: active %v, %d queued, paused %t, held %v", hub.ActiveTasks, hub.Queued, hub.Paused, hub.Held)
	}
	owners := make(map[string]string)
	for _, j := range o.jobs {
		for _, id := range slices.Concat([]string{j.task}, j.past, j.children) {
			owners[id] = j.id
		}
	}
	started := make(map[string][]string)
	seen := 0
	for opts := (client.ListTasksOptions{Limit: 1000}); ; {
		page, err := o.client.ListTasks(ctx, opts)
		if err != nil {
			return err
		}
		for _, t := range page.Tasks {
			// Every page repeats the unfinished tasks.
			if !t.Status.Terminal() {
				o.report.find("task %s is still %s at the end", t.ID, t.Status)
				continue
			}
			seen++
			if owners[t.ID] == "" {
				o.report.find("task %s came from no submission", t.ID)
			}
			if t.Source == "workflow" {
				// The workflow names the branch, and the inputs the sent part.
				started[t.ParentID] = append(started[t.ParentID], t.Workflow+" "+string(t.Inputs))
			}
		}
		if page.Next == "" {
			break
		}
		opts.Before = page.Next
	}
	o.report.Tasks = seen
	if seen != len(owners) {
		o.report.find("%d tasks were accepted and %d are on record", len(owners), seen)
	}
	o.checkChildren(started)
	return nil
}

// checkChildren looks for lost and repeated children. started has what each
// parent started.
func (o *operator) checkChildren(started map[string][]string) {
	for parent, children := range started {
		slices.Sort(children)
		if n := len(slices.Compact(slices.Clone(children))); n != len(children) {
			o.report.find("task %s started the same work twice: %q", parent, children)
		}
	}
	for _, j := range o.jobs {
		if j.workflow != sendsParts && j.workflow != hasBranches {
			continue
		}
		if n := len(started[j.task]); n != jobParts {
			o.report.find("task %s of %s started %d tasks, want %d", j.task, j.id, n, jobParts)
		}
	}
}

// checkRepository compares the branch of a project with its jobs: the work of
// each one is there and arrived once.
func (o *operator) checkRepository(ctx context.Context, env []string, project, repo string) error {
	subjects, err := git(ctx, env, repo, "log", "--first-parent", "--format=%s", branch)
	if err != nil {
		return err
	}
	merges := make(map[string]int)
	for subject := range strings.Lines(subjects) {
		merges[strings.TrimSpace(subject)]++
	}
	delete(merges, firstCommit)
	for _, j := range o.jobs {
		if j.project != project || j.workflow == sendsParts {
			continue
		}
		subject := fmt.Sprintf("Merge %q", j.summary())
		if n := merges[subject]; n != 1 {
			o.report.find("the work of %s (%s) arrived %d times", j.id, j.task, n)
		} else {
			o.report.Delivered++
		}
		delete(merges, subject)
		files := []string{j.id}
		if j.workflow == hasBranches {
			files = partsOf(j.id)
		}
		for _, id := range files {
			if data, err := os.ReadFile(filepath.Join(repo, jobFile(id))); err != nil || strings.TrimSpace(string(data)) != id {
				o.report.find("the file of %s is not in the checkout: %v", id, err)
			}
		}
	}
	for subject := range merges {
		o.report.find("%s has a commit of no job: %s", project, subject)
	}
	refs, err := git(ctx, env, repo, "for-each-ref", "--format=%(refname)")
	if err != nil {
		return err
	}
	for ref := range strings.FieldsSeq(refs) {
		task, ofTask := strings.CutPrefix(ref, "refs/heads/goworker/")
		switch {
		case ref == "refs/heads/"+branch:
		case ofTask && o.replaced(task):
			// The crash came between the branch and the success of the task.
			o.report.StrayBranches++
		case ofTask && slices.ContainsFunc(o.jobs, func(j *job) bool { return j.workflow == hasBranches && slices.Contains(j.children, task) }):
			o.report.ChildBranches++
		default:
			o.report.find("%s keeps %s", project, ref)
		}
	}
	status, err := git(ctx, env, repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	if status != "" {
		o.report.find("the checkout of %s has changes: %s", project, status)
	}
	if out, err := git(ctx, env, repo, "fsck", "--no-dangling", "--no-progress"); err != nil {
		o.report.find("git fsck of %s: %v %s", project, err, out)
	}
	return nil
}

// replaced reports whether another task took over the job of task.
func (o *operator) replaced(task string) bool {
	return slices.ContainsFunc(o.jobs, func(j *job) bool { return slices.Contains(j.past, task) })
}

// checkState looks at the files of a stopped daemon.
func checkState(ctx context.Context, state string, r *report) error {
	for _, dir := range []string{"workspaces", "deliveries"} {
		entries, err := os.ReadDir(filepath.Join(state, dir))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if len(entries) > 0 {
			r.find("%d directories stay in %s, such as %s", len(entries), dir, entries[0].Name())
		}
	}
	path := filepath.Join(state, "state.sqlite")
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	r.DatabaseBytes = info.Size()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		r.find("the database is damaged: %s", integrity)
	}
	return nil
}
