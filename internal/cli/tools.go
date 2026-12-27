package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// functionLanguages says the language of a file with code.
var functionLanguages = map[string]string{".go": "go", ".py": "python"}

// functionsCommand works with the tools made of code.
func functionsCommand(ctx context.Context, c *client.Client, args []string) error {
	yes := len(args) == 3 && args[0] == "on" && args[2] == "--yes"
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return answer(ctx)(c.Functions(ctx))
	case len(args) == 2 && args[0] == "show":
		f, err := functionNamed(ctx, c, args[1])
		if err != nil {
			return err
		}
		return printJSON(f)
	case len(args) == 3 && args[0] == "save":
		return saveFunction(ctx, c, args[1], args[2])
	case len(args) == 2 && args[0] == "check":
		check, err := c.CheckFunction(ctx, args[1])
		if err != nil {
			return err
		}
		if err := answer(ctx)(check, nil); err != nil {
			return err
		}
		if !check.Passed {
			return fmt.Errorf("the tool %s cannot be on yet", args[1])
		}
		return nil
	case len(args) == 3 && args[0] == "try":
		input, err := readFile(args[2])
		if err != nil {
			return err
		}
		if !json.Valid(input) {
			return usage(args[2] + " is not JSON")
		}
		return answer(ctx)(c.TryFunction(ctx, args[1], input))
	case len(args) == 2 && args[0] == "on" || yes:
		return answer(ctx)(c.PublishFunction(ctx, args[1], yes))
	case len(args) == 2 && args[0] == "discard":
		return answer(ctx)(c.DiscardFunction(ctx, args[1]))
	case len(args) == 2 && args[0] == "install":
		return answer(ctx)(c.InstallLanguage(ctx, args[1]))
	default:
		return usage(Usage("tools"))
	}
}

func readFile(path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(io.LimitReader(os.Stdin, client.MaxFunctionBytes))
	}
	return os.ReadFile(path)
}

func functionNamed(ctx context.Context, c *client.Client, name string) (client.Function, error) {
	list, err := c.Functions(ctx)
	if err != nil {
		return client.Function{}, err
	}
	i := slices.IndexFunc(list.Functions, func(f client.Function) bool { return f.Name == name })
	if i < 0 {
		return client.Function{}, fmt.Errorf("%w: there is no tool %s", errNoFunction, name)
	}
	return list.Functions[i], nil
}

var errNoFunction = errors.New("not found")

// saveFunction keeps a draft from a file: the code alone, which leaves the rest
// as it was, or everything as "tools show" writes it.
func saveFunction(ctx context.Context, c *client.Client, name, path string) error {
	data, err := readFile(path)
	if err != nil {
		return err
	}
	var draft client.FunctionDraft
	if language := functionLanguages[filepath.Ext(path)]; language != "" {
		current, err := functionNamed(ctx, c, name)
		if err != nil && !errors.Is(err, errNoFunction) {
			return err
		}
		draft = current.FunctionDraft
		draft.Language, draft.Source, draft.Unread = language, string(data), false
	} else {
		// What the daemon works out from the code is there too, and is not needed.
		var f client.Function
		if err := json.NewDecoder(bytes.NewReader(data)).Decode(&f); err != nil {
			return usage(path + " is neither code (.go or .py) nor the JSON of goworker tools show")
		}
		draft = f.FunctionDraft
	}
	return answer(ctx)(c.SaveFunction(ctx, name, draft))
}

// secretsCommand names or sets what the tools of the agents sign in with.
func secretsCommand(ctx context.Context, c *client.Client, args []string) error {
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		return answer(ctx)(c.Secrets(ctx))
	case len(args) == 2 && args[0] == "set":
		value, err := readPassword("Value of " + args[1])
		if err != nil {
			return usage(err.Error())
		}
		return answer(ctx)(c.SetSecret(ctx, args[1], value))
	default:
		return usage(Usage("secrets"))
	}
}
