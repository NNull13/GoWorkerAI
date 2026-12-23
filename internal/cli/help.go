package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// usagePrefix starts every usage line.
const usagePrefix = "usage: goworker "

// commandUsage is the single source of every command's usage line. It is
// printed on -h/--help and after an argument error.
var commandUsage = map[string]string{
	"init":            usagePrefix + "init [--dir DIR] [--template basic|coordinator] [--force]",
	"serve":           usagePrefix + "[--state-dir DIR] serve",
	"service":         usagePrefix + "[--state-dir DIR] service install|uninstall|status",
	"doctor":          usagePrefix + "doctor [FILE]",
	"config":          usagePrefix + "config validate FILE [--json] | apply FILE --expect REV|none|current [--yes] | show",
	"submit":          usagePrefix + "submit WORKFLOW --project ID [--input FILE|-] [--key KEY] [--base TASK]",
	"resubmit":        usagePrefix + "resubmit TASK [--cancel]",
	"list":            usagePrefix + "list [--all] [--before TASK] | --commit COMMIT",
	"status":          usagePrefix + "status [TASK]",
	"diff":            usagePrefix + "diff TASK",
	"autonomy":        usagePrefix + "autonomy pause [--reason REASON] | resume",
	"inbox":           usagePrefix + "inbox [--json]",
	"next":            usagePrefix + "next [--json]",
	"watch":           usagePrefix + "watch TASK",
	"wait":            usagePrefix + "wait TASK... [--until attention|terminal] [--any|--all] [--timeout DURATION]",
	"cancel":          usagePrefix + "cancel TASK [--tree]",
	"repin":           usagePrefix + "repin TASK",
	"pause":           usagePrefix + "pause [--reason REASON]",
	"resume":          usagePrefix + "resume [--force]",
	"handle":          usagePrefix + `handle TASK --note "..."`,
	"deliver":         usagePrefix + "deliver TASK [--into BRANCH] [--squash|--merge] [--keep-branch] [--dry-run] [--confirm-protected BRANCH]",
	"approvals":       usagePrefix + "approvals list | show TASK|APPROVAL",
	"approve":         usagePrefix + "approve TASK|APPROVAL [--hash HASH] [--reason TEXT]",
	"reject":          usagePrefix + "reject TASK|APPROVAL --reason REASON [--hash HASH]",
	"request-changes": usagePrefix + "request-changes TASK|APPROVAL [--hash HASH] --feedback TEXT|- | --feedback-file FILE|-",
	"recover":         usagePrefix + "recover show|discard|keep|retry TASK",
	"usage":           usagePrefix + "usage [--days N]",
	"team":            usagePrefix + "team [--json]",
	"triggers":        usagePrefix + "triggers list | log [ID] | pause ID | resume ID | run|fire ID --request-id ID [--input FILE|-]",
	"report":          usagePrefix + "report TASK [--json]",
	"logs":            usagePrefix + "logs TASK [--step ID [--round N] [--repair N] [--tail BYTES]]",
	"storage":         usagePrefix + "storage stats | prune [--older-than DURATION] [--max-bytes N] [--dry-run]",
	"token":           usagePrefix + "token create NAME [--expires DURATION] | list | revoke NAME",
	"whoami":          usagePrefix + "whoami",
	"mcp":             usagePrefix + "[--state-dir DIR] mcp",
	"eval":            usagePrefix + "eval list [--cases DIR] | run WORKFLOW [--profile P] [--input NAME] [--label NAME] [--cases DIR] [--only CASE,...] [--repeat N] [--timeout DURATION] [--approve] [--out FILE] | report RESULTS... [--out FILE]",
	"agent":           usagePrefix + "agent help|tools [query]|describe <tool>|call <tool> --json <json|->|task submit --workflow W --inputs <json|-> [--base TASK]|task status <id>|note <text|->|mcp|skill|team",
	"help":            usagePrefix + "help --agent",
}

// Usage returns the usage line of command. An unknown command gets the list
// of all commands.
func Usage(command string) string {
	if line, ok := commandUsage[command]; ok {
		return line
	}
	return usagePrefix + "[--state-dir DIR] " + strings.Join(slices.Sorted(maps.Keys(commandUsage)), "|")
}

// WantsHelp reports whether args, the arguments after the command name, ask
// for help. Any argument counts, so a flag value of -h or --help prints usage.
func WantsHelp(args []string) bool {
	return slices.Contains(args, "-h") || slices.Contains(args, "--help")
}

// PrintUsage writes the usage line of command to w.
func PrintUsage(w io.Writer, command string) error {
	_, err := fmt.Fprintln(w, Usage(command))
	return err
}

// withUsage appends the command's usage line to an argument error that does
// not carry one yet.
func withUsage(command string, err error) error {
	var exit ExitError
	if !errors.As(err, &exit) || exit.Code != 2 || strings.Contains(exit.Message, usagePrefix) {
		return err
	}
	exit.Message += "\n" + Usage(command)
	return exit
}
