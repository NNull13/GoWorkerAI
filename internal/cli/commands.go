package cli

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"runtime/debug"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// Deps supplies composition-root wiring to the operator CLI without importing
// concrete agent adapters into internal/cli.
type Deps struct {
	Registry *agents.Registry
	Adapters manifest.Adapters
	Auth     map[string]func(ctx context.Context, executable string) string
	Flags    map[string]func(access string, network bool) ([]string, error)
	Warnings map[string]string
	// Templates holds the example configurations whose workflows are ready to add.
	Templates fs.FS
	// StateDir is the private daemon state directory, where artifacts live.
	StateDir string
}

// Run dispatches one operator CLI command. globals holds the global flags the
// user passed, rendered for shell reuse, so printed hints reach the same daemon.
func Run(ctx context.Context, deps Deps, c *client.Client, args []string, globals string) error {
	ctx, args = withOutput(ctx, args, globals)
	return withUsage(args[0], dispatch(ctx, deps, c, args, globals))
}

func dispatch(ctx context.Context, deps Deps, c *client.Client, args []string, globals string) error {
	switch args[0] {
	case "init":
		return InitCommand(ctx, args[1:])
	case "config":
		return ConfigCommand(ctx, deps.Adapters, c, args[1:])
	case "submit":
		return submit(ctx, c, args[1:])
	case "resubmit":
		return resubmit(ctx, c, args[1:])
	case "version":
		if len(args) != 1 {
			return usage(Usage("version"))
		}
		info, _ := debug.ReadBuildInfo()
		_, err := fmt.Println(versionText(info))
		return err
	case "doctor":
		if len(args) > 2 {
			return usage(Usage("doctor"))
		}
		return doctor(ctx, deps, c, args[1:])
	case "list", "status", "cancel", "repin", "pause", "resume", "approvals":
		return control(ctx, deps.Adapters, c, args, globals)
	case "autonomy":
		return autonomyCommand(ctx, c, args[1:])
	case "start-approval":
		return startApproval(ctx, c, args[1:])
	case "diff":
		return diffCommand(ctx, c, args[1:])
	case "choose":
		return choosePath(ctx, c, args[1:])
	case "answer":
		return answerTask(ctx, c, args[1:])
	case "workflows":
		return workflowsCommand(ctx, deps, c, args[1:])
	case "result":
		if len(args) != 2 {
			return usage(Usage("result"))
		}
		return answer(ctx)(c.TaskResult(ctx, args[1]))
	case "handle":
		return handleTask(ctx, c, args[1:])
	case "deliver":
		return deliverTask(ctx, c, args[1:])
	case "resolve":
		return resolveConflict(ctx, c, args[1:])
	case "approve", "reject":
		return decide(ctx, c, args)
	case "request-changes":
		return requestChanges(ctx, c, args)
	case "inbox", "next":
		return inboxCommand(ctx, c, args, globals)
	case "recover":
		return recoverCommand(ctx, c, args[1:])
	case "models":
		return modelsReport(ctx, c, args[1:], os.Stdout)
	case "limits":
		return limitsReport(ctx, c, args[1:], os.Stdout)
	case "usage":
		return usageReport(ctx, c, args[1:])
	case "report":
		return reportCommand(ctx, c, args[1:])
	case "logs":
		return logsCommand(ctx, c, args[1:])
	case "team":
		if len(args) > 2 || len(args) == 2 && args[1] == "work" {
			return teamCommand(ctx, deps, c, args[1:])
		}
		return TeamCommand(ctx, c, args[1:], os.Stdout)
	case "triggers":
		return triggersCommand(ctx, deps, c, args[1:])
	case "tools":
		return functionsCommand(ctx, c, args[1:])
	case "projects":
		return projectsCommand(ctx, deps, c, args[1:])
	case "connections":
		return connectionsCommand(ctx, deps, c, args[1:])
	case "skills":
		return skillsCommand(ctx, deps, c, args[1:])
	case "secrets":
		return secretsCommand(ctx, c, args[1:])
	case "storage":
		return storageCommand(ctx, c, args[1:])
	case "token":
		return tokenCommand(ctx, c, args[1:])
	case "whoami":
		if len(args) != 1 {
			return usage(Usage("whoami"))
		}
		return answer(ctx)(c.WhoAmI(ctx))
	case "watch":
		if len(args) != 2 {
			return usage(Usage("watch"))
		}
		return watch(ctx, deps.Adapters, c, args[1])
	case "wait":
		return waitCommand(ctx, c, args[1:])
	default:
		return unknownCommand(args[0])
	}
}

func control(ctx context.Context, adapters manifest.Adapters, c *client.Client, args []string, globals string) error {
	var response any
	var err error
	switch {
	case args[0] == "list":
		response, err = listTasks(ctx, c, args[1:])
	case args[0] == "status" && len(args) == 1:
		response, err = c.Hub(ctx)
	case args[0] == "status" && len(args) == 2:
		return statusTask(ctx, c, args[1], func(task client.Task) { printDelivery(ctx, adapters, c, task) })
	case args[0] == "cancel" && len(args) == 2:
		response, err = c.CancelTask(ctx, args[1])
	case args[0] == "cancel" && len(args) == 3 && args[2] == "--tree":
		response, err = c.CancelTaskTree(ctx, args[1])
	case args[0] == "repin" && len(args) == 2:
		response, err = c.RepinTask(ctx, args[1])
	case args[0] == "pause" && len(args) == 1:
		response, err = c.Pause(ctx, "")
	case args[0] == "pause" && len(args) == 3 && args[1] == "--reason":
		response, err = c.Pause(ctx, args[2])
	case args[0] == "resume" && len(args) == 1:
		response, err = c.Resume(ctx)
	case args[0] == "resume" && len(args) == 2 && args[1] == "--force":
		response, err = c.ResumeForce(ctx)
	case args[0] == "approvals" && (len(args) == 1 || len(args) == 2 && args[1] == "list"):
		response, err = c.ListApprovals(ctx)
	case args[0] == "approvals" && len(args) == 3 && args[1] == "show":
		var approval client.Approval
		approval, err = resolveApproval(ctx, c, args[2])
		if err == nil && approval.State == client.ApprovalPending {
			// The commands follow the text that a person reads first.
			if outputOf(ctx).text {
				defer PrintDecisionHints(os.Stderr, approval, globals)
			} else {
				PrintDecisionHints(os.Stderr, approval, globals)
			}
		}
		response = approval
	default:
		return usage(Usage(args[0]))
	}
	if err != nil {
		return err
	}
	return answer(ctx)(response, nil)
}
