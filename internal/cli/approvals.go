package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const needsHash = "approve needs --hash when input is not a terminal"

func decide(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 2 {
		return usage(Usage(args[0]))
	}
	approve := args[0] == "approve"
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hash := flags.String("hash", "", "subject hash or a prefix of at least 12 characters")
	reason := flags.String("reason", "", "decision reason")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || (!approve && *reason == "") {
		return usage(Usage(args[0]))
	}
	askUser := approve && *hash == ""
	blind := askUser && !promptIsTTY()
	// Only the start of a task is approved without a hash.
	if blind && !strings.HasPrefix(args[1], "t_") {
		return usage(needsHash)
	}
	approval, err := resolveApproval(ctx, c, args[1])
	if err != nil {
		if done, startErr := decideStart(ctx, c, args[1], approve, *reason); done {
			return startErr
		}
		return err
	}
	if blind {
		return usage(needsHash)
	}
	if askUser {
		if !confirmApproval(approval) {
			return ExitError{Code: 1, Message: "approval not confirmed"}
		}
	} else if err := checkHash(approval, *hash); err != nil {
		return err
	}
	decision := client.DecisionReject
	if approve {
		decision = client.DecisionApprove
	}
	response, err := c.Decide(ctx, approval.ID, client.DecisionRequest{Decision: decision, Hash: approval.Hash, Reason: *reason})
	if err != nil {
		return err
	}
	return answer(ctx)(response, nil)
}

// requestChanges asks for the reviewed agent step to run again with feedback.
func requestChanges(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 2 {
		return usage(Usage(args[0]))
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hash := flags.String("hash", "", "subject hash or a prefix of at least 12 characters")
	feedback := flags.String("feedback", "", "what the agent should change, or - to read stdin")
	file := flags.String("feedback-file", "", "file with the feedback, or - for stdin")
	if err := flags.Parse(args[2:]); err != nil || flags.NArg() != 0 || (*feedback == "") == (*file == "") {
		return usage(Usage(args[0]))
	}
	if *feedback == "-" {
		*feedback, *file = "", "-"
	}
	if *file != "" {
		data, err := ReadFeedback(*file)
		if err != nil {
			return usage(err.Error())
		}
		*feedback = data
	}
	if strings.TrimSpace(*feedback) == "" || len(*feedback) > tasks.MaxFeedbackBytes {
		return usage(fmt.Sprintf("feedback must not be empty and must be at most %d bytes", tasks.MaxFeedbackBytes))
	}
	approval, err := resolveApproval(ctx, c, args[1])
	if err != nil {
		return err
	}
	if err := checkHash(approval, *hash); err != nil {
		return err
	}
	response, err := c.Decide(ctx, approval.ID, client.DecisionRequest{
		Decision: client.DecisionRequestChanges, Hash: approval.Hash, Feedback: *feedback,
	})
	if err != nil {
		return err
	}
	return answer(ctx)(response, nil)
}

// ReadFeedback reads reviewer feedback from a file path or stdin ("-").
func ReadFeedback(path string) (string, error) {
	var input io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		input = f
	}
	data, err := io.ReadAll(io.LimitReader(input, int64(tasks.MaxFeedbackBytes+1+len(utf8BOM))))
	return string(bytes.TrimPrefix(data, utf8BOM)), err
}

// approvalIDPrefix starts every approval ID; any other reference is a task ID.
const approvalIDPrefix = "ap_"

// minHashPrefix is the shortest subject hash prefix that identifies an approval.
const minHashPrefix = 12

// resolveApproval finds the approval ref names: an approval ID, or the single
// pending approval of a task.
func resolveApproval(ctx context.Context, c *client.Client, ref string) (client.Approval, error) {
	if strings.HasPrefix(ref, approvalIDPrefix) {
		return c.GetApproval(ctx, ref)
	}
	pending, err := c.ListApprovals(ctx)
	if err != nil {
		return client.Approval{}, err
	}
	i := slices.IndexFunc(pending.Approvals, func(a client.Approval) bool { return a.TaskID == ref })
	if i < 0 {
		return client.Approval{}, ExitError{Code: 3, Message: "task " + ref + " has no pending approval"}
	}
	return pending.Approvals[i], nil
}

// checkHash accepts an empty hash or a prefix of the approval's current hash
// that is at least minHashPrefix long. A hash that is not a prefix is stale.
func checkHash(approval client.Approval, given string) error {
	switch {
	case given == "":
		return nil
	case !strings.HasPrefix(approval.Hash, given):
		return ExitError{Code: 4, Message: "hash does not match the current approval; read it again with: goworker approvals show " + approval.ID}
	case len(given) < minHashPrefix && given != approval.Hash:
		return usage(fmt.Sprintf("--hash needs at least %d characters", minHashPrefix))
	}
	return nil
}

// confirmApproval shows what approving authorizes and asks y/N.
func confirmApproval(approval client.Approval) bool {
	var subject struct {
		Evidence []struct {
			Step string `json:"step"`
		} `json:"evidence"`
	}
	_ = json.Unmarshal(approval.Subject, &subject)
	steps := make([]string, len(subject.Evidence))
	for i, e := range subject.Evidence {
		steps[i] = e.Step
	}
	fmt.Fprintf(promptOut, "Approve task %s (%s), after step %d\nevidence: %s\nhash: %.*s\nApprove? [y/N] ",
		approval.TaskID, approval.ID, approval.Step, strings.Join(steps, ", "), minHashPrefix, approval.Hash)
	var answer string
	_, _ = fmt.Fscanln(promptIn, &answer)
	return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes")
}

// PrintDecisionHints writes the copy-pasteable decision commands for a pending
// approval. It writes to w (stderr) so the JSON on stdout stays
// machine-readable. globals is inserted after "goworker" and is empty or ends
// with a space.
func PrintDecisionHints(w io.Writer, a client.Approval, globals string) {
	fmt.Fprintf(w, "approve: goworker %sapprove %s --hash %s\nreject:  goworker %sreject %s --reason \"...\"\n",
		globals, a.ID, a.Hash, globals, a.ID)
	if a.MaxRevisions == 0 {
		return
	}
	fmt.Fprintf(w, "revisions: %d of %d requested\n", a.Revisions, a.MaxRevisions)
	if a.Revisions < a.MaxRevisions {
		fmt.Fprintf(w, "changes: goworker %srequest-changes %s --hash %s --feedback \"...\"\n", globals, a.ID, a.Hash)
	}
}
