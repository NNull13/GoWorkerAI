package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/client/guide"
	"github.com/NNull13/GoWorkerAI/v2/internal/agentmcp"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli"
	"github.com/NNull13/GoWorkerAI/v2/internal/eval"
)

// agentHelp is the condensed operating guide. `goworker help --agent` prints it
// and the operator MCP server sends it as its initialize instructions.
//
//go:embed agent_help.txt
var agentHelp string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, cli.ErrorText(err))
		os.Exit(cli.ExitStatus(err))
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("goworker", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	state := flags.String("state-dir", "", "private daemon state directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return printHelp(cli.Help)
		}
		return usage(err.Error() + "\n" + cli.Usage(""))
	}
	args = flags.Args()
	if len(args) == 0 {
		return usage(cli.Welcome())
	}
	if args[0] == "agent" {
		return agentmcp.Run(ctx, args[1:])
	}
	if cli.WantsHelp(args[1:]) {
		return cli.PrintUsage(os.Stdout, args[0])
	}
	if args[0] == "help" {
		if len(args) == 1 {
			return printHelp(cli.Help)
		}
		if len(args) != 2 || args[1] != "--agent" {
			return usage(cli.Usage("help"))
		}
		return printHelp(agentHelp)
	}
	if args[0] == "eval" && eval.Offline(args[1:]) {
		return eval.Run(ctx, eval.Deps{}, args[1:], os.Stdout)
	}
	if isOfflineCommand(args) {
		return cli.Run(ctx, cliDeps(), nil, args, "")
	}
	if *state == "" {
		if stateDirGiven(flags) {
			return usage("--state-dir needs a directory\n" + cli.Usage(""))
		}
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
	if args[0] == "guide" {
		if len(args) != 1 {
			return usage(cli.Usage("guide"))
		}
		program, err := os.Executable()
		if err != nil {
			return fmt.Errorf("locate goworker: %w", err)
		}
		return printHelp(guide.Text(guide.Install{Program: program, StateDir: stateDir}))
	}
	if args[0] == "serve" {
		if len(args) != 1 {
			return usage(cli.Usage("serve"))
		}
		return serve(ctx, daemonDeps(stateDir))
	}
	connection := client.New(client.SocketPath(stateDir))
	if path := os.Getenv(client.OperatorTokenFileEnv); path != "" {
		connection = client.NewWithTokenFile(client.SocketPath(stateDir), path)
	}
	defer connection.CloseIdleConnections()
	if args[0] == "eval" {
		deps := eval.Deps{Client: connection, StateDir: stateDir, Adapters: manifestAdapters(), FormatReport: cli.FormatReport}
		return cli.DaemonDown(eval.Run(ctx, deps, args[1:], os.Stdout), stateDir)
	}
	if args[0] == "mcp" {
		if len(args) != 1 {
			return usage(cli.Usage("mcp"))
		}
		return agentmcp.RunOperator(ctx, connection, agentHelp, os.Stdin, os.Stdout)
	}
	if args[0] == "stop" {
		return cli.RunStop(ctx, connection, args[1:], globalArgs(flags, stateDir), stateDir, os.Stdout, cli.UserServiceManager)
	}
	if args[0] == "service" {
		return cli.RunService(ctx, connection, args[1:], stateDir, os.Stdout, cli.UserServiceManager)
	}
	deps := cliDeps()
	deps.StateDir = stateDir
	return cli.DaemonDown(cli.Run(ctx, deps, connection, args, globalArgs(flags, stateDir)), stateDir)
}

func printHelp(text string) error {
	_, err := io.WriteString(os.Stdout, text)
	return err
}

func isOfflineCommand(args []string) bool {
	switch args[0] {
	case "init", "version":
		return true
	case "config":
		return len(args) >= 2 && (args[1] == "validate" || args[1] == "try")
	case "doctor":
		return len(args) >= 2 && args[1] != "--json"
	default:
		return false
	}
}

func usage(message string) error { return cli.ExitError{Code: 2, Message: message} }

// stateDirGiven reports whether the person passed --state-dir, even empty.
func stateDirGiven(flags *flag.FlagSet) bool {
	var given bool
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "state-dir" })
	return given
}

// globalArgs renders the global flags the user passed that change which
// daemon a command reaches, so a printed command can be pasted as is. The
// result is empty or ends with a space.
func globalArgs(flags *flag.FlagSet, stateDir string) string {
	var out string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "state-dir" {
			out += "--state-dir " + cli.ShellQuote(stateDir) + " "
		}
	})
	return out
}
