package approval

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// CheckAnswer refuses an answer that the action cannot be carried out with.
// Action is nil for an approval that only lets the task go on.
func CheckAnswer(cfg workflows.Catalog, action *tasks.Action, answer tasks.ActionAnswer) error {
	invalid := func(format string, args ...any) error {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf(format, args...)}
	}
	if action == nil {
		if answer.Answer != tasks.AnswerDo || len(answer.Data) > 0 || answer.ConfirmProtected != "" {
			return invalid("this approval has no action to answer about")
		}
		return nil
	}
	switch answer.Answer {
	case tasks.AnswerSkip:
		return nil
	case tasks.AnswerDone:
		if action.Why != tasks.AskUncertain {
			return invalid("the action %s did not run, so it cannot be done already", action.Step)
		}
		return nil
	case tasks.AnswerDo:
	default:
		return invalid("unknown answer %q, want %q or %q", answer.Answer, tasks.AnswerSkip, tasks.AnswerDone)
	}
	data := action.Data
	if len(answer.Data) > 0 {
		if action.Fixed {
			return invalid("the data of %s names what it changes, so it cannot be corrected here", action.Step)
		}
		if data = answer.Data; len(data) > tasks.MaxActionData {
			return invalid("the data of an action is limited to %d KiB", tasks.MaxActionData>>10)
		}
	}
	if err := checkData(cfg, action, data); err != nil {
		return invalid("%w", err)
	}
	if target := action.Target; target != nil && target.Protected != "" && answer.ConfirmProtected != target.Protected {
		return &fault.Error{Kind: fault.RailBlocked, Err: fmt.Errorf("branch %s is protected: repeat its name to change it, with --confirm-protected (confirm_protected in the API)", target.Protected)}
	}
	return nil
}

// checkData checks the data against what the action takes.
func checkData(cfg workflows.Catalog, action *tasks.Action, data json.RawMessage) error {
	var given map[string]json.RawMessage
	if err := json.Unmarshal(data, &given); err != nil || given == nil {
		return fmt.Errorf("the data of %s must be an object", action.Step)
	}
	for _, name := range action.Required {
		if value := strings.TrimSpace(string(given[name])); value == "" || value == "null" || value == `""` {
			return fmt.Errorf("give a value to %s", name)
		}
	}
	tool, ok := cfg.ActionByName(action.Name)
	if !ok {
		return fmt.Errorf("there is no action %q", action.Name)
	}
	if tool.Kind != workflows.KindBuiltin {
		return tools.Validate(tool.InputSchema, data)
	}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		i := slices.IndexFunc(tool.Inputs, func(f functions.Field) bool { return f.Name == name })
		if i < 0 {
			return fmt.Errorf("the action %q does not take %q", action.Name, name)
		}
		if !functions.Holds(tool.Inputs[i].Type, given[name]) {
			return fmt.Errorf("%s must be of type %s", name, tool.Inputs[i].Type)
		}
	}
	return nil
}
