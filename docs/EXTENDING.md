# Extending GoWorkerAI

What you can add, from the easiest to the one that needs the most code. The first four need no change to the program: you do them in the window, and they go in your [configuration](CONFIGURATION.md).

| You want | You add | Where |
| --- | --- | --- |
| A step that calculates, asks an API or sends something | A [tool with code](CONFIGURATION.md#tools-made-of-code), in Go or Python, and a [step that uses it](CONFIGURATION.md#tool-steps) | **Tools**, then **+ Tool** in the workflow |
| A service that agents use while they work | An [MCP server](CONFIGURATION.md#tools), by its address or its command | **Tools** |
| Know-how for an agent | A [skill](CONFIGURATION.md#skills), a guide in Markdown | **Team**, in the form of a member |
| A program of yours that starts work or follows it | A [webhook](CONFIGURATION.md#webhooks), or the [API](API.md) with the Go package `client` | Outside |
| Another agent, trigger, or kind of step or tool for everyone | A package of this repository | Below |

## A step with your own code

Something goes in, your code does its work, something comes out:

```go
package tool

import "strings"

type Input struct {
	Text string `json:"text"` // What to count
}

type Output struct {
	Words int `json:"words"` // How many words it has
}

// Run does the work. Return an error to say what went wrong.
func Run(in Input) (Output, error) {
	return Output{Words: len(strings.Fields(in.Text))}, nil
}
```

1. In **Tools**, press **+ New tool** and write it. The window reads the inputs and the outputs from the code.
2. Give it an example: what goes in and what must come out. It cannot be on until its examples pass.
3. In a workflow, press **+ Tool**, choose it, and say what each input receives.
4. A later agent reads what it returns, and a decision can look at it: `count.words is more than 500`.

The same tool can also be given to agents, in **Team**.

## Changing the program

Each capability is a folder with an interface, its implementations below it, and one place that registers them. Read [Architecture](ARCHITECTURE.md) for what may import what; `internal/archtest` checks it.

| To add | Write | Register it in |
| --- | --- | --- |
| An agent | A package in `internal/agents` that implements `agents.Agent` | `newRegistry`, in `cmd/goworker/wiring.go`. See [How to add an agent](ARCHITECTURE.md#how-to-add-an-agent). |
| A trigger | A package in `internal/triggers` that implements `triggers.Source` | Its name in `triggers/source.go`, what its rules can read in `triggers/conditions.go`, its fields in `internal/manifest/triggers.go`, and its construction in `internal/hub/triggering` |
| A kind of tool | A package in `internal/tools` with its runner | `cmd/goworker/wiring.go`, and its fields in `internal/manifest/tools.go` |
| A language for tools with code | How to read it in `internal/functions`, and how to run it in `internal/tools/code` | The same packages |
| A kind of step | Its rules in `internal/workflows` and its run in `internal/hub/execution` | The execution dispatcher or `StepRun.Run`, and its fields in `internal/manifest/steps.go` |

Workflow sends and parallel joins share child admission, waiting, cancellation, and result handling. Workspace adapters that support parallel joins provide snapshots and a recoverable combine operation.

Before a new kind of step, see whether a tool does the job: it needs no change here. A trigger and a kind of step also need their part of the window, in `desktop/frontend/app`, with every text in English and Spanish.

[Contributing](CONTRIBUTING.md) has the checks to run, and what each kind of extension must prove.
