//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// standInName is the name under which the program answers as an agent CLI. The
// daemon finds it first in its PATH.
const standInName = "claude"

// Faults that the stand-in injects. Each one is recorded before it happens, so
// a failure without a record is a finding.
const (
	faultQuota   = "quota"
	faultLogin   = "login"
	faultNetwork = "network"
	faultCut     = "cut" // the CLI ends without a result
)

// faultChance is how often one invocation fails with each fault.
var faultChance = []struct {
	fault   string
	percent int
}{{faultQuota, 3}, {faultLogin, 1}, {faultNetwork, 3}, {faultCut, 2}}

var (
	jobInPrompt  = regexp.MustCompile(`endurance job (p\d+-\d{6}(?:-\d)?)`)
	partInPrompt = regexp.MustCompile(`Do part (\d) of the job\.`)
)

const splitPrompt = "Split the job into its parts."

// standIn answers as the provider's CLI does: it reads a prompt, writes the
// file that the job asks for in the workspace, or splits the job, and prints its
// events. dir is where it records what it did.
func standIn(dir string, args []string, in io.Reader, out io.Writer) int {
	switch {
	case slices.Contains(args, "--version"):
		fmt.Fprintln(out, "9.9.9 (Claude Code)")
		return 0
	case len(args) > 1 && args[0] == "auth":
		fmt.Fprintln(out, `{"loggedIn":true}`)
		return 0
	}
	prompt, err := io.ReadAll(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	found := jobInPrompt.FindSubmatch(prompt)
	if found == nil {
		fmt.Fprintln(os.Stderr, "the prompt names no job")
		return 1
	}
	job, answer := string(found[1]), "Wrote the file of the job."
	split := bytes.Contains(prompt, []byte(splitPrompt))
	if split {
		answer = splitJob(job)
	} else if part := partInPrompt.FindSubmatch(prompt); part != nil {
		job += "-" + string(part[1])
	}
	workspace, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fault := pickFault(rand.IntN(100))
	if fault != "" {
		// The workspace is named after its task.
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(workspace)+"."+fault), nil, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	emit(out, map[string]any{"type": "system", "subtype": "init", "session_id": "endurance"})
	time.Sleep(time.Duration(200+rand.IntN(2800)) * time.Millisecond)
	// The path is relative: an agent that outlives its daemon must not bring
	// back a workspace that was removed meanwhile.
	if !split {
		if err := writeJob(job); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	switch fault {
	case faultQuota:
		reset := time.Now().Add(time.Duration(3+rand.IntN(12)) * time.Second).Unix()
		emit(out, map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": fmt.Sprintf("Claude AI usage limit reached|%d", reset)})
		return 1
	case faultLogin:
		emit(out, map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "Invalid API key · Please run /login"})
		return 1
	case faultNetwork:
		emit(out, map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "API Error: Connection error."})
		return 1
	case faultCut:
		return 0
	}
	emit(out, map[string]any{
		"type": "result", "subtype": "success", "result": answer, "total_cost_usd": 0.001,
		"usage": map[string]int{"input_tokens": 100, "output_tokens": 10, "cache_read_input_tokens": 50},
	})
	return 0
}

// splitJob answers with the inputs of a job for each part of job.
func splitJob(job string) string {
	var list []map[string]string
	for _, part := range partsOf(job) {
		list = append(list, jobInputs(part))
	}
	// Marshalling strings cannot fail.
	answer, _ := json.Marshal(map[string]any{"parts": list})
	return string(answer)
}

// pickFault maps roll, from 0 to 99, to a fault or to "".
func pickFault(roll int) string {
	for _, f := range faultChance {
		if roll < f.percent {
			return f.fault
		}
		roll -= f.percent
	}
	return ""
}

func writeJob(job string) error {
	path := jobFile(job)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(job+"\n"), 0o600)
}

// jobFile is the path of the file that a job adds to its repository.
func jobFile(job string) string { return filepath.Join("done", job+".txt") }

func emit(out io.Writer, event map[string]any) {
	// Encoding a map of plain values cannot fail; a closed pipe ends the run.
	_ = json.NewEncoder(out).Encode(event)
}
