package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/config"
	"github.com/NNull13/GoWorkerAI/internal/runner"
	"github.com/NNull13/GoWorkerAI/internal/runstore"
)

func runCommand(ctx context.Context, c *client, args []string) error {
	switch args[0] {
	case "config":
		return configCommand(ctx, c, args[1:])
	case "submit":
		return submit(ctx, c, args[1:])
	case "doctor":
		if len(args) > 2 {
			return usage("usage: goworker doctor [FILE]")
		}
		return doctor(ctx, c, args[1:])
	case "list", "status", "cancel", "resume", "approvals":
		return control(ctx, c, args)
	case "approve", "reject":
		return decide(ctx, c, args)
	case "watch":
		if len(args) != 2 {
			return usage("usage: goworker watch TASK")
		}
		return watch(ctx, c, args[1])
	default:
		return usage("unknown command: " + args[0])
	}
}

func configCommand(ctx context.Context, c *client, args []string) error {
	if len(args) == 1 && args[0] == "show" {
		var rev runstore.Revision
		if err := c.call(ctx, http.MethodGet, "/config", nil, &rev); err != nil {
			return err
		}
		return printJSON(map[string]any{"revision": rev.ID, "config": json.RawMessage(rev.Data)})
	}
	if len(args) < 2 || (args[0] != "apply" && args[0] != "validate") {
		return usage("usage: goworker config validate FILE | apply FILE --expect REV [--yes] | show")
	}
	cfg, err := config.Load(args[1])
	if err != nil {
		return usage(err.Error())
	}
	if args[0] == "validate" {
		if len(args) != 2 {
			return usage("usage: goworker config validate FILE")
		}
		return printJSON(map[string]bool{"valid": true})
	}
	flags := flag.NewFlagSet("config apply", flag.ContinueOnError)
	expect := flags.String("expect", "", "expected revision or none")
	yes := flags.Bool("yes", false, "confirm reviewed authority changes")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || *expect == "" {
		return usage("usage: goworker config apply FILE --expect REV [--yes]")
	}
	payload, err := cfg.Canonical()
	if err != nil {
		return usage(err.Error())
	}
	var rev runstore.Revision
	if err := c.call(ctx, http.MethodPost, "/config", map[string]any{
		"config": json.RawMessage(payload), "expected": *expect, "confirm": *yes,
	}, &rev); err != nil {
		return err
	}
	return printJSON(map[string]string{"revision": rev.ID})
}

func submit(ctx context.Context, c *client, args []string) error {
	if len(args) == 0 {
		return usage("usage: goworker submit WORKFLOW --project ID --input FILE|- [--key KEY]")
	}
	flags := flag.NewFlagSet("submit", flag.ContinueOnError)
	project := flags.String("project", "", "project ID")
	input := flags.String("input", "", "JSON input file or - for stdin")
	key := flags.String("key", "", "idempotency key")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *project == "" {
		return usage("usage: goworker submit WORKFLOW --project ID --input FILE|- [--key KEY]")
	}
	data := []byte("{}")
	if *input != "" {
		var err error
		data, err = readInput(*input)
		if err != nil {
			return usage(err.Error())
		}
	}
	var task runstore.Task
	if err := c.call(ctx, http.MethodPost, "/tasks", map[string]any{
		"workflow": args[0], "project": *project, "inputs": json.RawMessage(data), "key": *key,
	}, &task); err != nil {
		return err
	}
	return printJSON(task)
}

func readInput(path string) ([]byte, error) {
	var input io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		input = f
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit || !json.Valid(data) {
		return nil, fmt.Errorf("input must be valid JSON of at most %d bytes", limit)
	}
	return data, nil
}

func control(ctx context.Context, c *client, args []string) error {
	method := http.MethodGet
	var path string
	switch {
	case args[0] == "list" && len(args) == 1:
		path = "/tasks"
	case args[0] == "status" && len(args) == 2:
		path = "/tasks/" + url.PathEscape(args[1])
	case args[0] == "cancel" && len(args) == 2:
		path, method = "/tasks/"+url.PathEscape(args[1])+"/cancel", http.MethodPost
	case args[0] == "resume" && len(args) == 1:
		path, method = "/resume", http.MethodPost
	case args[0] == "approvals" && len(args) == 2 && args[1] == "list":
		path = "/approvals"
	case args[0] == "approvals" && len(args) == 3 && args[1] == "show":
		path = "/approvals/" + url.PathEscape(args[2])
	default:
		return usage("invalid arguments for " + args[0])
	}
	var response json.RawMessage
	if err := c.call(ctx, method, path, nil, &response); err != nil {
		return err
	}
	return printJSON(response)
}

func decide(ctx context.Context, c *client, args []string) error {
	if len(args) < 2 {
		return usage("usage: goworker approve ID --hash HASH | reject ID --reason REASON")
	}
	approve := args[0] == "approve"
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	hash := flags.String("hash", "", "complete subject hash")
	reason := flags.String("reason", "", "decision reason")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || (approve && *hash == "") || (!approve && *reason == "") {
		return usage("usage: goworker approve ID --hash HASH | reject ID --reason REASON")
	}
	path := "/approvals/" + url.PathEscape(args[1])
	if !approve {
		var approval runstore.Approval
		if err := c.call(ctx, http.MethodGet, path, nil, &approval); err != nil {
			return err
		}
		*hash = approval.Hash
	}
	var response json.RawMessage
	if err := c.call(ctx, http.MethodPost, path, map[string]any{"approve": approve, "hash": *hash, "reason": *reason}, &response); err != nil {
		return err
	}
	return printJSON(response)
}

func watch(ctx context.Context, c *client, id string) error {
	path := "/tasks/" + url.PathEscape(id)
	var last int64
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		var task runstore.Task
		if err := c.call(ctx, http.MethodGet, path, nil, &task); err != nil {
			return err
		}
		var events []runstore.Event
		if err := c.call(ctx, http.MethodGet, path+"/events", nil, &events); err != nil {
			return err
		}
		for _, event := range events {
			if event.Seq > last {
				if err := printJSON(event); err != nil {
					return err
				}
				last = event.Seq
			}
		}
		switch task.Status {
		case runstore.Succeeded:
			return nil
		case runstore.Failed:
			return exitError{10, task.Reason}
		case runstore.Cancelled:
			return exitError{11, task.Reason}
		case runstore.Interrupted:
			return exitError{12, task.Reason}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func doctor(ctx context.Context, c *client, args []string) error {
	var cfg config.Config
	var err error
	if len(args) == 1 {
		cfg, err = config.Load(args[0])
	} else {
		var active runstore.Revision
		err = c.call(ctx, http.MethodGet, "/config", nil, &active)
		if err == nil {
			cfg, err = config.Parse(active.Data)
		}
	}
	if err != nil {
		return err
	}
	profiles := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		profiles = append(profiles, name)
	}
	sort.Strings(profiles)
	for _, name := range profiles {
		profile := cfg.Profiles[name]
		version := "built-in"
		if profile.Adapter != "fake" {
			executable := cfg.Executables[profile.Adapter]
			if executable == "" {
				executable = profile.Adapter
			}
			version, err = runner.Version(ctx, executable)
			if err != nil {
				return fmt.Errorf("profile %s: %w", name, err)
			}
		}
		if err := printJSON(map[string]string{"profile": name, "adapter": profile.Adapter, "version": version}); err != nil {
			return err
		}
	}
	return nil
}

func printJSON(value any) error { return json.NewEncoder(os.Stdout).Encode(value) }
