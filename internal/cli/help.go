package cli

import (
	_ "embed"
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
	"init":            usagePrefix + "init [--dir DIR] [--template basic|starter|coordinator] [--force]",
	"serve":           usagePrefix + "[--state-dir DIR] serve",
	"service":         usagePrefix + "[--state-dir DIR] service install|uninstall|status",
	"stop":            usagePrefix + "[--state-dir DIR] stop [--force]",
	"doctor":          usagePrefix + "doctor [FILE]",
	"config":          usagePrefix + "config validate FILE [--json] | try FILE WORKFLOW DECISION [--values JSON|-] | diff FILE | apply FILE [--expect REV|none|current] [--yes] [--repin] | show | set FIELD=VALUE... [--yes] [--repin] [--dry-run]",
	"submit":          usagePrefix + "submit WORKFLOW --project ID [--input FILE|-] [--key KEY] [--base TASK] [--acceptance TEXT]",
	"resubmit":        usagePrefix + "resubmit TASK [--cancel]",
	"list":            usagePrefix + "list [--all] [--before TASK] | --commit COMMIT",
	"status":          usagePrefix + "status [TASK]",
	"diff":            usagePrefix + "diff TASK",
	"autonomy":        usagePrefix + "autonomy pause [--reason REASON] | resume",
	"start-approval":  usagePrefix + "start-approval on | off",
	"inbox":           usagePrefix + "inbox [--json]",
	"next":            usagePrefix + "next [--json]",
	"watch":           usagePrefix + "watch TASK",
	"wait":            usagePrefix + "wait TASK... [--until attention|terminal] [--any|--all] [--timeout DURATION]",
	"cancel":          usagePrefix + "cancel TASK [--tree]",
	"repin":           usagePrefix + "repin TASK",
	"choose":          usagePrefix + "choose TASK PATH",
	"answer":          usagePrefix + "answer TASK TEXT|-",
	"workflows":       usagePrefix + "workflows [NAME] | show NAME | templates | add NAME [--template T [--by MEMBER]] [--file FILE|-] [FIELD=VALUE...] [--yes] [--dry-run] | set NAME FIELD=VALUE... [--yes] [--dry-run] | rename NAME NEW [--yes] [--dry-run] | remove NAME [--yes] [--dry-run]",
	"result":          usagePrefix + "result TASK",
	"pause":           usagePrefix + "pause [--reason REASON]",
	"resume":          usagePrefix + "resume [--force]",
	"handle":          usagePrefix + `handle TASK --note "..."`,
	"deliver":         usagePrefix + "deliver TASK [--into BRANCH] [--squash|--merge] [--keep-branch] [--dry-run] [--confirm-protected BRANCH]",
	"resolve":         usagePrefix + "resolve TASK [--into BRANCH]",
	"approvals":       usagePrefix + "approvals list | show TASK|APPROVAL",
	"approve":         usagePrefix + "approve TASK|APPROVAL [--hash HASH] [--reason TEXT] [--data FILE|-] [--confirm-protected BRANCH] [--skip|--done]",
	"reject":          usagePrefix + "reject TASK|APPROVAL --reason REASON [--hash HASH]",
	"request-changes": usagePrefix + "request-changes TASK|APPROVAL [--hash HASH] --feedback TEXT|- | --feedback-file FILE|-",
	"recover":         usagePrefix + "recover show|discard|keep|retry TASK",
	"models":          usagePrefix + "models [PROVIDER] [--refresh] [--json]",
	"limits":          usagePrefix + "limits [--refresh] [--json]",
	"usage":           usagePrefix + "usage [--days N]",
	"team":            usagePrefix + "team [--json] | work [--days N] | show NAME | add NAME role=ROLE provider=PROVIDER [--like MEMBER] [--file FILE|-] [FIELD=VALUE...] [--yes] [--dry-run] | set NAME FIELD=VALUE... [--yes] [--dry-run] | remove NAME [--yes] [--dry-run]",
	"tools":           usagePrefix + "tools list | show NAME | save NAME FILE|- | check NAME | try NAME FILE|- | on NAME [--yes] | discard NAME | install go",
	"projects":        usagePrefix + "projects list | show NAME | add FOLDER [NAME] [FIELD=VALUE...] [--yes] [--dry-run] | set NAME FIELD=VALUE... [--yes] [--dry-run] | remove NAME [--yes] [--dry-run]",
	"connections":     usagePrefix + "connections list | kinds | show NAME | try NAME | add KIND [NAME] [FIELD=VALUE...] [--key] [--to MEMBER,...] [--yes] [--dry-run] | set NAME [FIELD=VALUE...] [--key] [--to MEMBER,...] [--yes] [--dry-run] | remove NAME [--yes] [--dry-run]",
	"skills":          usagePrefix + "skills list | add FOLDER [--yes] [--dry-run] | remove NAME [--yes] [--dry-run]",
	"secrets":         usagePrefix + "secrets list | set NAME",
	"triggers":        usagePrefix + "triggers list | show ID | add ID source=SOURCE workflow=WORKFLOW [--file FILE|-] [FIELD=VALUE...] [--yes] [--dry-run] | set ID FIELD=VALUE... [--yes] [--dry-run] | remove ID [--yes] [--dry-run] | log [ID] | try ID | start ID [ITEM] | pause ID | resume ID | password ID | key ID | webhooks | run|fire ID --request-id ID [--input FILE|-]",
	"report":          usagePrefix + "report TASK [--json]",
	"logs":            usagePrefix + "logs TASK [--step ID [--round N] [--repair N] [--tail BYTES]]",
	"storage":         usagePrefix + "storage stats | prune [--older-than DURATION] [--max-bytes N] [--dry-run]",
	"token":           usagePrefix + "token create NAME [--expires DURATION] | list | revoke NAME",
	"whoami":          usagePrefix + "whoami",
	"mcp":             usagePrefix + "[--state-dir DIR] mcp",
	"eval":            usagePrefix + "eval list [--cases DIR] | run WORKFLOW [--profile P] [--input NAME] [--label NAME] [--cases DIR] [--only CASE,...] [--repeat N] [--timeout DURATION] [--approve] [--out FILE] | report RESULTS... [--out FILE]",
	"agent":           usagePrefix + "agent help|tools [query]|describe <tool>|call <tool> --json <json|->|task submit --workflow W --inputs <json|-> [--project P] [--base TASK] [--acceptance TEXT]|task status <id>|note <text|->|mcp|skill|team",
	"guide":           usagePrefix + "[--state-dir DIR] guide",
	"version":         usagePrefix + "version",
	"help":            usagePrefix + "help [--agent]",
}

// generalUsage is the usage line of goworker itself.
const generalUsage = usagePrefix + "[--state-dir DIR] COMMAND [ARGUMENTS]"

// Help is the text of goworker --help: the first steps and every command with
// what it does.
//
//go:embed help.txt
var Help string

// Welcome returns the part of Help that goworker prints without a command: how
// to call it and the first steps.
func Welcome() string {
	steps, _, _ := strings.Cut(Help, "\n\nSet up\n")
	return steps + "\n\nRun goworker --help to list every command."
}

// maxUsage is the longest usage that stays on one line.
const maxUsage = 120

// Usage returns the usage of command. An unknown command, and the empty one, get
// that of goworker itself. A long one has a line for each thing that it does.
func Usage(command string) string {
	line, ok := commandUsage[command]
	if !ok {
		return generalUsage
	}
	if len(line) > maxUsage {
		return strings.ReplaceAll(line, " | ", "\n       goworker "+command+" ")
	}
	return line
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
	if _, known := commandUsage[command]; !known || !errors.As(err, &exit) || exit.Code != 2 || strings.Contains(exit.Message, usagePrefix) {
		return err
	}
	exit.Message += "\n" + Usage(command)
	return exit
}

// unknownCommand is the failure for a command that does not exist. It names
// the closest command when one is a letter or two away, and where to list them.
func unknownCommand(command string) error {
	message := "unknown command: " + command
	if match := closestCommand(command); match != "" {
		message += "\ndid you mean " + match + "?"
	}
	return usage(message + "\nrun goworker --help to list the commands")
}

// closestCommand returns the one command within two edits of name, or "" when
// none is, or when two are equally close.
func closestCommand(name string) string {
	best, bestDistance, tied := "", 3, false
	for _, command := range slices.Sorted(maps.Keys(commandUsage)) {
		switch distance := editDistance(name, command); {
		case distance < bestDistance:
			best, bestDistance, tied = command, distance, false
		case distance == bestDistance:
			tied = true
		}
	}
	if tied || bestDistance >= len(name) {
		return ""
	}
	return best
}

// editDistance counts the insertions, deletions and substitutions that turn a into b.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diagonal := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			diagonal, row[j] = row[j], min(row[j]+1, row[j-1]+1, diagonal+cost)
		}
	}
	return row[len(b)]
}
