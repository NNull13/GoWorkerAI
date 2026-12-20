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
	state := flags.String("state-dir", os.Getenv("GOWORKER_STATE_DIR"), "private daemon state directory")
	if err := flags.Parse(args); err != nil {
		return usage(err.Error())
	}
	args = flags.Args()
	if len(args) == 0 {
		return usage("usage: goworker [--state-dir DIR] serve|doctor|config|submit|list|status|watch|cancel|approvals|approve|reject|resume")
	}
	if *state == "" {
		home, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		*state = filepath.Join(home, "goworker")
	}
	stateDir, err := filepath.Abs(*state)
	if err != nil {
		return err
	}
	if args[0] == "serve" && len(args) == 1 {
		return daemon.Serve(ctx, stateDir)
	}
	connection := client.New(daemon.SocketPath(stateDir))
	defer connection.CloseIdleConnections()
	var globals string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "state-dir" {
			globals = "--state-dir " + shellQuote(stateDir) + " "
		}
	})
	return runCommand(ctx, connection, args, globals)
}

func usage(message string) error { return exitError{code: 2, message: message} }
