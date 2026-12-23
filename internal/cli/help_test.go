package cli

import (
	"errors"
	"strings"
	"testing"
)

func TestWantsHelp(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		args []string
		want bool
	}{
		{"none", nil, false},
		{"task", []string{"t_0001"}, false},
		{"short", []string{"-h"}, true},
		{"flag value is not special-cased", []string{"--note", "-h"}, true},
		{"long after task", []string{"t_0001", "--help"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := WantsHelp(tt.args); got != tt.want {
				t.Fatalf("WantsHelp(%q) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestWithUsage(t *testing.T) {
	t.Parallel()
	other := errors.New("boom")
	for _, tt := range []struct {
		name    string
		command string
		err     error
		want    string
	}{
		{"nil", "status", nil, ""},
		{"not an exit error", "status", other, "boom"},
		{"other exit code", "status", ExitError{Code: 3, Message: "missing"}, "missing"},
		{"adds usage", "status", usage("bad"), "bad\n" + Usage("status")},
		{"keeps usage", "status", usage(Usage("watch")), Usage("watch")},
		{"unknown command keeps its own text", "nope", usage("unknown command: nope"), "unknown command: nope"},
		{"a file with errors", "config", invalidFile{other}, "boom"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := withUsage(tt.command, tt.err)
			switch {
			case tt.err == nil && got != nil:
				t.Fatalf("got %v, want nil", got)
			case tt.err != nil && (got == nil || got.Error() != tt.want):
				t.Fatalf("got %v, want %q", got, tt.want)
			}
		})
	}
}

func TestUnknownCommand(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		command string
		want    string
	}{
		{"nothing close", "foo", "unknown command: foo\nrun goworker --help to list the commands"},
		{"one letter away", "lst", "unknown command: lst\ndid you mean list?\nrun goworker --help to list the commands"},
		{"one letter more", "statuss", "unknown command: statuss\ndid you mean status?\nrun goworker --help to list the commands"},
		{"two letters away", "stauts", "unknown command: stauts\ndid you mean status?\nrun goworker --help to list the commands"},
		{"three letters away", "statusxyz", "unknown command: statusxyz\nrun goworker --help to list the commands"},
		{"two commands equally close", "lig", "unknown command: lig\nrun goworker --help to list the commands"},
		{"too short to guess", "x", "unknown command: x\nrun goworker --help to list the commands"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := unknownCommand(tt.command)
			if got := withUsage(tt.command, err); got.Error() != tt.want || ExitStatus(got) != 2 {
				t.Fatalf("got %q (exit %d), want %q (exit 2)", got, ExitStatus(got), tt.want)
			}
		})
	}
}

func TestUsageLinesNameTheirCommand(t *testing.T) {
	t.Parallel()
	for command, line := range commandUsage {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			if !strings.HasPrefix(line, usagePrefix) || !strings.Contains(line, command) {
				t.Fatalf("usage of %s = %q", command, line)
			}
		})
	}
}

func TestEveryCommandHasUsage(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"init", "serve", "service", "stop", "doctor", "config", "submit", "resubmit", "list", "status", "diff",
		"inbox", "next", "watch", "cancel", "repin", "pause", "resume", "handle", "deliver", "approvals", "approve",
		"reject", "request-changes", "recover", "usage", "team", "triggers", "report", "storage", "mcp", "eval", "agent", "version", "help",
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			if _, ok := commandUsage[command]; !ok {
				t.Fatalf("command %s has no usage line", command)
			}
		})
	}
}
