//go:build unix

// Command endurance runs a real daemon for hours while it kills it at random
// and injects provider failures, and then checks that no task was lost, no
// work was delivered twice and no slot stayed taken. It uses no provider: the
// program itself stands in for the agent CLI.
//
//	go run ./evals/endurance -duration 4h -jobs 300 -kills 50 -out endurance.json
//
// It works in a directory of its own and signals only the daemons it started.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const firstCommit = "First commit"

var projects = []string{"p0", "p1", "p2"}

func main() {
	if filepath.Base(os.Args[0]) == standInName {
		os.Exit(standIn(filepath.Join(filepath.Dir(os.Args[0]), "..", "faults"), os.Args[1:], os.Stdin, os.Stdout))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := command(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "endurance:", err)
		os.Exit(1)
	}
}

// options are the arguments of the command.
type options struct {
	duration time.Duration
	jobs     int
	kills    int
	every    time.Duration
	stall    time.Duration
	binary   string
	out      string
}

func command(ctx context.Context, args []string, out io.Writer) error {
	var opts options
	flags := flag.NewFlagSet("endurance", flag.ContinueOnError)
	flags.DurationVar(&opts.duration, "duration", 4*time.Hour, "how long to submit work and kill the daemon")
	flags.IntVar(&opts.jobs, "jobs", 300, "fewest jobs to submit; the run goes on until it reaches them")
	flags.IntVar(&opts.kills, "kills", 50, "times to kill the daemon, spread at random over the duration")
	flags.DurationVar(&opts.every, "every", 3*time.Second, "average time between two jobs")
	flags.DurationVar(&opts.stall, "stall", 3*time.Minute, "a task that does not change for this long is stuck")
	flags.StringVar(&opts.binary, "goworker", "", "goworker binary to test; built from this checkout by default")
	flags.StringVar(&opts.out, "out", "", "file for the report as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 || opts.duration <= 0 || opts.jobs < 1 || opts.kills < 0 || opts.every <= 0 || opts.stall <= 0 {
		return errors.New("invalid arguments; see -h")
	}
	r, err := endure(ctx, opts, out)
	if r == nil {
		return err
	}
	if opts.out != "" {
		data, marshalErr := json.MarshalIndent(r, "", "  ")
		if marshalErr != nil {
			return errors.Join(err, marshalErr)
		}
		err = errors.Join(err, os.WriteFile(opts.out, append(data, '\n'), 0o600))
	}
	r.print(out)
	if err != nil {
		return err
	}
	if len(r.Findings) > 0 {
		return fmt.Errorf("%d findings", len(r.Findings))
	}
	return nil
}

// endure does one run. The report is nil if the run could not start. The
// directory of a run with findings is kept.
func endure(ctx context.Context, opts options, out io.Writer) (r *report, retErr error) {
	// The path of the socket has to fit in about 100 bytes.
	work, err := os.MkdirTemp("/tmp", "gw-endurance-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr == nil && r != nil && len(r.Findings) == 0 {
			retErr = os.RemoveAll(work)
			return
		}
		fmt.Fprintln(out, "the state, the repositories and the log of the daemon are kept in", work)
	}()
	d, err := prepare(ctx, work, opts.binary)
	if err != nil {
		return nil, err
	}
	defer d.log.Close()
	c := client.New(client.SocketPath(d.state))
	defer c.CloseIdleConnections()
	if err := d.start(ctx, c); err != nil {
		return nil, err
	}
	stopped := false
	defer func() {
		if !stopped {
			retErr = errors.Join(retErr, d.stop())
		}
	}()
	if err := publish(ctx, c, work); err != nil {
		return nil, err
	}
	r = &report{StartedAt: time.Now().UTC(), Machine: fmt.Sprintf("%s/%s, %d CPUs", runtime.GOOS, runtime.GOARCH, runtime.NumCPU()), Faults: map[string]int{}}
	o := &operator{client: c, faults: filepath.Join(work, "faults"), report: r}
	err = o.drive(ctx, d, opts, out)
	r.WorkMS = time.Since(r.StartedAt).Milliseconds()
	if err != nil {
		return r, err
	}
	if err := o.checkDaemon(ctx); err != nil {
		return r, err
	}
	stopped = true
	if err := d.stop(); err != nil {
		r.find("%v", err)
	}
	for _, project := range projects {
		if err := o.checkRepository(ctx, d.env, project, filepath.Join(work, project)); err != nil {
			return r, err
		}
	}
	if err := checkState(ctx, d.state, r); err != nil {
		return r, err
	}
	err = r.countFaults(o.faults)
	return r, err
}

// prepare creates the repositories, the stand-in and the daemon of a run.
func prepare(ctx context.Context, work, binary string) (*daemon, error) {
	d := &daemon{binary: binary, state: filepath.Join(work, "state"), env: runEnv(filepath.Join(work, "bin"), filepath.Join(work, "home"))}
	for _, dir := range []string{"bin", "home", "faults"} {
		if err := os.Mkdir(filepath.Join(work, dir), 0o700); err != nil {
			return nil, err
		}
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if err := os.Symlink(self, filepath.Join(work, "bin", standInName)); err != nil {
		return nil, err
	}
	if d.binary == "" {
		d.binary = filepath.Join(work, "bin", "goworker")
		build := exec.CommandContext(ctx, "go", "build", "-o", d.binary, "github.com/NNull13/GoWorkerAI/v2/cmd/goworker")
		if out, err := build.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("build goworker: %w: %s", err, out)
		}
	}
	for _, project := range projects {
		repo := filepath.Join(work, project)
		if err := os.MkdirAll(filepath.Join(repo, "done"), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(repo, "done", "README.md"), []byte("One file per job.\n"), 0o600); err != nil {
			return nil, err
		}
		for _, args := range [][]string{
			{"init", "--quiet", "--initial-branch=" + branch},
			{"add", "."},
			{"-c", "user.name=Endurance", "-c", "user.email=endurance@goworker.invalid", "commit", "--quiet", "-m", firstCommit},
		} {
			if _, err := git(ctx, d.env, repo, args...); err != nil {
				return nil, err
			}
		}
	}
	d.log, err = os.OpenFile(filepath.Join(work, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	return d, err
}

func publish(ctx context.Context, c *client.Client, work string) error {
	roots := make(map[string]any)
	for _, project := range projects {
		roots[project] = map[string]any{
			"root": filepath.Join(work, project), "max_parallel": 2,
			"check": map[string]any{"argv": []string{"/bin/sh", "-c", "sleep 0.2; test -f done/README.md"}, "timeout": "1m"},
		}
	}
	inputs := map[string]any{
		"summary": map[string]any{"type": "string", "max_bytes": 200},
		"brief":   map[string]any{"type": "string", "required": true, "max_bytes": 1000},
	}
	partFields := []any{
		map[string]any{"name": "summary", "type": "string", "required": true, "max_bytes": 200},
		map[string]any{"name": "brief", "type": "string", "required": true, "max_bytes": 1000},
	}
	batch := []any{
		map[string]any{"id": "split", "type": "agent", "profile": "reader", "prompt": splitPrompt, "output": map[string]any{
			"fields": []any{map[string]any{"name": "parts", "type": "list", "required": true, "max_items": jobParts, "fields": partFields}}}},
		map[string]any{"id": "send", "type": "workflow", "workflow": "plain", "for_each": "split.parts", "on_failure": "continue", "with": map[string]any{
			"summary": map[string]any{"from": "item.summary"}, "brief": map[string]any{"from": "item.brief"}}},
	}
	var branches []any
	for part := range jobParts {
		branches = append(branches, map[string]any{"name": fmt.Sprintf("part-%d", part+1), "steps": []any{
			map[string]any{"id": fmt.Sprintf("write-%d", part+1), "type": "agent", "profile": "stand-in", "prompt": fmt.Sprintf("Do part %d of the job.", part+1)},
		}})
	}
	steps := []any{map[string]any{"id": "write", "type": "agent", "profile": "stand-in"}, map[string]any{"id": "check", "type": "check"}}
	approval := map[string]any{"id": "approve", "type": "approval", "of": []string{"write", "check"}, "policy": "always"}
	config, err := json.Marshal(map[string]any{
		"apiVersion": "goworker/v1", "max_slots": 6, "projects": roots,
		"profiles": map[string]any{
			"stand-in": map[string]any{"adapter": standInName, "access": "edit", "timeout": "1m"},
			"reader":   map[string]any{"adapter": standInName, "access": "read_only", "timeout": "1m"},
		},
		"rails": map[string]any{"git": map[string]any{"integrate": map[string]any{"into": []string{branch}}}},
		"workflows": map[string]any{
			"plain":    map[string]any{"projects": projects, "inputs": inputs, "steps": steps},
			"approved": map[string]any{"projects": projects, "inputs": inputs, "steps": append(slices.Clone(steps), approval)},
			sendsParts: map[string]any{"projects": projects, "inputs": inputs, "steps": batch},
			hasBranches: map[string]any{"projects": projects, "inputs": inputs, "steps": []any{
				map[string]any{"id": "write", "type": "parallel", "branches": branches}, map[string]any{"id": "check", "type": "check"}, approval,
			}},
		},
	})
	if err != nil {
		return err
	}
	_, err = c.PublishConfig(ctx, client.PublishConfigRequest{Expected: "none", Config: config, Confirm: true})
	return err
}

// killTimes returns n random moments of the first d, in order.
func killTimes(n int, d time.Duration) []time.Duration {
	times := make([]time.Duration, n)
	for i := range times {
		times[i] = rand.N(d)
	}
	slices.Sort(times)
	return times
}

// drive submits jobs and kills the daemon for the duration, then waits until
// every job is done or stuck. Two of the kills come while a task waits for the
// ones it started, one for each kind of step that does so.
func (o *operator) drive(ctx context.Context, d *daemon, opts options, out io.Writer) error {
	start := time.Now()
	aims := []string{sendsParts, hasBranches}[:min(opts.kills, 2)]
	kills := killTimes(opts.kills-len(aims), opts.duration)
	arm := func() {
		if len(kills) > 0 {
			d.killAfter(kills[0] - time.Since(start))
		}
	}
	arm()
	var nextJob time.Duration
	nextNote := time.Minute
	for {
		elapsed := time.Since(start)
		working := elapsed < opts.duration || o.next < opts.jobs
		if !working && o.open() == 0 && len(kills) == 0 {
			return nil
		}
		err := o.step(ctx)
		if err == nil && working && elapsed >= nextJob {
			nextJob = elapsed + rand.N(2*opts.every)
			err = o.submit(ctx)
		}
		if err != nil && errors.As(err, new(*client.TransportError)) {
			// The daemon died before it answered, which the restart below heals.
			select {
			case <-d.done:
				err = nil
			case <-time.After(time.Second):
			}
		}
		if err != nil {
			return err
		}
		aim := slices.IndexFunc(aims, o.waits)
		if err == nil && aim >= 0 && !d.ended() {
			d.killAfter(0)
			<-d.done
		} else {
			aim = -1
		}
		if d.ended() {
			switch {
			case aim >= 0:
				aims = slices.Delete(aims, aim, aim+1)
				o.report.KillsWaiting++
			case len(kills) == 0 || time.Since(start) < kills[0]:
				return fmt.Errorf("the daemon died by itself: %s", d.cmd.ProcessState)
			default:
				kills = kills[1:]
			}
			o.report.Kills++
			if err := d.start(ctx, o.client); err != nil {
				return err
			}
			arm()
		}
		if stuck := o.stuck(opts.stall); len(stuck) > 0 {
			for _, s := range stuck {
				o.report.find("stuck: %s", s)
			}
			return errors.New("the run stopped at a stuck task")
		}
		if elapsed >= nextNote {
			nextNote += time.Minute
			o.report.MaxMemoryKiB = max(o.report.MaxMemoryKiB, d.memory(ctx))
			fmt.Fprintf(out, "%s  %d jobs, %d open, %d kills, %d findings\n", elapsed.Round(time.Second), len(o.jobs), o.open(), o.report.Kills, len(o.report.Findings))
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(pollInterval):
		}
	}
}
