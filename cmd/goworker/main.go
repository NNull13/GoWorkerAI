package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/daemon"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitStatus(err))
	}
}

type exitError struct {
	code    int
	message string
}

func (e exitError) Error() string { return e.message }

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("goworker", flag.ContinueOnError)
	state := flags.String("state-dir", "", "private daemon state directory")
	if err := flags.Parse(args); err != nil {
		return usage(err.Error())
	}
	args = flags.Args()
	if len(args) == 0 {
		return usage("usage: goworker [--state-dir DIR] serve|service|doctor|config|submit|list|status|watch|cancel|approvals|approve|reject|resume")
	}
	if *state == "" {
		dir, err := client.DefaultStateDir()
		if err != nil {
			return err
		}
		*state = dir
	}
	stateDir, err := filepath.Abs(*state)
	if err != nil {
		return err
	}
	if args[0] == "serve" && len(args) == 1 {
		return daemon.Serve(ctx, daemonDeps(stateDir))
	}
	connection := client.New(daemon.SocketPath(stateDir))
	defer connection.CloseIdleConnections()
	if args[0] == "service" {
		return serviceCommand(ctx, connection, args[1:], stateDir, os.Stdout, userServiceManager)
	}
	return runCommand(ctx, connection, args, globalArgs(flags, stateDir))
}

func usage(message string) error { return exitError{code: 2, message: message} }

// globalArgs renders the global flags the user passed that change which
// daemon a command reaches, so a printed command can be pasted as is. The
// result is empty or ends with a space.
func globalArgs(flags *flag.FlagSet, stateDir string) string {
	var out string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "state-dir" {
			out += "--state-dir " + shellQuote(stateDir) + " "
		}
	})
	return out
}
