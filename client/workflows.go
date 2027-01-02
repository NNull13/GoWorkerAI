package client

import "encoding/json"

// WorkflowList is the answer of [Client.Workflows], sorted by name.
type WorkflowList struct {
	Workflows []WorkflowInfo `json:"workflows"`
}

// WorkflowInfo says what a workflow is for, what a task of it needs, and what
// it gives back.
type WorkflowInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Projects are the ones that a task of the workflow can work on.
	Projects []string `json:"projects"`
	// Inputs are the fields of the inputs of [SubmitTaskRequest].
	Inputs []WorkflowField `json:"inputs"`
	// StartsFrom names the input that holds the branch or the pull request that
	// a task starts with, if any.
	StartsFrom string `json:"starts_from,omitempty"`
	// Returns are the fields of the data that a task hands over at the end, which
	// is empty when it answers only with text.
	Returns []WorkflowField `json:"returns"`
	// ChangesFiles says that an agent of the workflow may change the project.
	ChangesFiles bool `json:"changes_files"`
	// Actions are what the workflow does outside the workspace, such as merge or
	// the name of a tool, in order.
	Actions []string `json:"actions"`
	// NeedsPerson says that a step may wait for a person to approve.
	NeedsPerson bool `json:"needs_person"`
}

// WorkflowField is a value that a workflow takes or gives back. Type is string,
// integer, boolean, decimal or, only in what it gives back, list.
type WorkflowField struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	// MaxBytes bounds a string.
	MaxBytes int      `json:"max_bytes,omitempty"`
	Enum     []string `json:"enum,omitempty"`
	// Fields are those of each item of a list, which has at most MaxItems.
	MaxItems int             `json:"max_items,omitempty"`
	Fields   []WorkflowField `json:"fields,omitempty"`
}

// MaxResultFiles is the most files that a [TaskResult] lists.
const MaxResultFiles = 500

// TaskResult is what a task gives back to whoever asked for it. A task that is
// not finished has what it made so far.
type TaskResult struct {
	Task     string     `json:"task"`
	Workflow string     `json:"workflow"`
	Project  string     `json:"project"`
	Status   TaskStatus `json:"status"`
	Reason   string     `json:"reason,omitempty"`
	// Finished says that the task never runs again.
	Finished bool `json:"finished"`
	// AnswerNeeded is the question that the task waits on, if any.
	AnswerNeeded *AgentQuestion `json:"answer_needed,omitempty"`
	// Step is the one whose answer this is, if any gave one yet. The answer is in
	// Data when the step declares what it returns, as the Returns of
	// [WorkflowInfo] say, and in Text otherwise. TextTruncated says that a part
	// of Text is missing.
	Step          string          `json:"step,omitempty"`
	Data          json.RawMessage `json:"data,omitempty"`
	Text          string          `json:"text,omitempty"`
	TextTruncated bool            `json:"text_truncated,omitempty"`
	// Branch and Commit have the finished work, if it changed files.
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
	// ChangedFiles are at most MaxResultFiles, and FilesOmitted counts the rest.
	// FilesUnknown says that the change can no longer be read.
	ChangedFiles []string `json:"changed_files"`
	FilesOmitted int      `json:"files_omitted,omitempty"`
	FilesUnknown bool     `json:"files_unknown,omitempty"`
	// Actions are what the task did outside its workspace, in order.
	Actions []ActionResult `json:"actions"`
}

// ActionResult is an action step that ended. Data is what the action answered,
// such as the url of a pull request.
type ActionResult struct {
	Step string `json:"step"`
	Name string `json:"name"`
	// Skipped says that a person left it out or that there was nothing to do.
	Skipped bool            `json:"skipped,omitempty"`
	Data    json.RawMessage `json:"data"`
}
