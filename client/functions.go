package client

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

const (
	// checkTimeout leaves time for the first compilation on a small computer.
	checkTimeout = 6 * time.Minute
	// installTimeout leaves time to download a language.
	installTimeout = 30 * time.Minute
)

// Function is a tool made of code: a draft, or what the configuration has.
type Function struct {
	Name string `json:"name"`
	FunctionDraft
	// Draft says that this is a draft, and Published that the configuration has a
	// tool with this name. With both, the draft has changes that are not on.
	Draft     bool `json:"draft"`
	Published bool `json:"published"`
	// Inputs, Outputs and Keys are what the code says about itself.
	Inputs  []FunctionField `json:"inputs"`
	Outputs []FunctionField `json:"outputs"`
	Keys    []FunctionKey   `json:"keys"`
	// Network says that the code can reach beyond this computer, and Rehearsable
	// that its requests can be answered without sending them.
	Network     bool              `json:"network"`
	Rehearsable bool              `json:"rehearsable"`
	Problems    []FunctionProblem `json:"problems"`
}

// FunctionDraft is what a person writes. It can be half done.
type FunctionDraft struct {
	Description string `json:"description"`
	// Language is go or python.
	Language string `json:"language"`
	Source   string `json:"source"`
	// Outside says that it sends, publishes, pays or deletes something.
	Outside  bool              `json:"outside"`
	Examples []FunctionExample `json:"examples"`
	// Unread says that the code came from a file, and nobody said that they read
	// it. The daemon does not run it until somebody does.
	Unread bool `json:"unread,omitempty"`
}

// FunctionExample is an input with what must come out of it.
type FunctionExample struct {
	Input map[string]json.RawMessage `json:"input"`
	// Output has the fields to compare. The others can have any value.
	Output map[string]FunctionExpect `json:"output,omitempty"`
	// Fails says that the function must return an error, which contains Error.
	Fails bool   `json:"fails,omitempty"`
	Error string `json:"error,omitempty"`
	// Answer is what the service would answer when the example is a rehearsal.
	Answer *FunctionAnswer `json:"answer,omitempty"`
}

// FunctionExpect compares one field: Is is exactly, contains or any.
type FunctionExpect struct {
	Is    string          `json:"is"`
	Value json.RawMessage `json:"value,omitempty"`
}

// FunctionAnswer is the pretended answer of a service.
type FunctionAnswer struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

// FunctionField is one value that goes in or comes out. Its type is string,
// integer, decimal or boolean.
type FunctionField struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	Optional    bool   `json:"optional,omitempty"`
}

// FunctionKey is an environment variable that the code reads. Its value is the
// secret of the daemon that Secret names.
type FunctionKey struct {
	Name   string `json:"name"`
	Secret string `json:"secret"`
	// Set says that the secret has a value.
	Set bool `json:"set"`
}

// FunctionProblem is something to correct in the code. Line is 0 without a place.
type FunctionProblem struct {
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// FunctionLanguage is a language on the computer of the daemon.
type FunctionLanguage struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	// Installed says that it is there. Download is the size in bytes of what the
	// daemon can download when it is not.
	Installed  bool  `json:"installed"`
	Download   int64 `json:"download,omitempty"`
	Installing bool  `json:"installing,omitempty"`
}

// FunctionList is every function, and the languages that can run them.
type FunctionList struct {
	Functions []Function         `json:"functions"`
	Languages []FunctionLanguage `json:"languages"`
}

// FunctionCheck is what a check found. Passed says that the function can be on.
type FunctionCheck struct {
	Function Function          `json:"function"`
	Passed   bool              `json:"passed"`
	Problems []FunctionProblem `json:"problems"`
	Examples []FunctionResult  `json:"examples"`
}

// FunctionResult is what one example did.
type FunctionResult struct {
	Passed bool `json:"passed"`
	// Skipped says that the code cannot be rehearsed, so the example did not run.
	Skipped bool `json:"skipped,omitempty"`
	// Invalid says why the example itself cannot run.
	Invalid string `json:"invalid,omitempty"`
	// Reason is a code for Invalid: unknown, type, no_value or no_key, of Field.
	Reason  string             `json:"reason,omitempty"`
	Field   string             `json:"field,omitempty"`
	Wrong   []FunctionMismatch `json:"wrong,omitempty"`
	Outcome FunctionOutcome    `json:"outcome"`
}

// FunctionMismatch is a field that came out in another way. Without a field, Got
// is how the whole run ended.
type FunctionMismatch struct {
	Field string `json:"field,omitempty"`
	Got   string `json:"got"`
}

// FunctionOutcome is what one run did.
type FunctionOutcome struct {
	Output map[string]json.RawMessage `json:"output,omitempty"`
	Error  string                     `json:"error,omitempty"`
	// Late says that it took too long, so nobody knows all that it did.
	Late bool `json:"late,omitempty"`
	// Sent are the requests of a rehearsal, which nobody received.
	Sent []FunctionSent `json:"sent,omitempty"`
	// Log is what the code printed.
	Log string `json:"log,omitempty"`
}

// FunctionSent is a request that a rehearsal answered.
type FunctionSent struct {
	Method string `json:"method"`
	URL    string `json:"url"`
	Body   string `json:"body,omitempty"`
}

// PublishFunctionRequest turns a draft on. Confirm accepts what it changes for
// the workflows that use it.
type PublishFunctionRequest struct {
	Confirm bool `json:"confirm,omitempty"`
}

// TryFunctionRequest runs a function once for real.
type TryFunctionRequest struct {
	Input json.RawMessage `json:"input"`
}

// Functions lists the tools made of code.
func (c *Client) Functions(ctx context.Context) (FunctionList, error) {
	return call[FunctionList](ctx, c, http.MethodGet, "/functions", nil, 0)
}

// SaveFunction keeps a draft and says what its code means.
func (c *Client) SaveFunction(ctx context.Context, name string, draft FunctionDraft) (Function, error) {
	path, err := resourcePath("functions", name)
	if err != nil {
		return Function{}, err
	}
	return call[Function](ctx, c, http.MethodPost, path, draft, MaxFunctionBytes)
}

// DiscardFunction deletes a draft. What the configuration has stays.
func (c *Client) DiscardFunction(ctx context.Context, name string) (Acceptance, error) {
	return onFunction[Acceptance](ctx, c, name, "discard", 0, struct{}{})
}

// CheckFunction compiles a function and runs its examples.
func (c *Client) CheckFunction(ctx context.Context, name string) (FunctionCheck, error) {
	return onFunction[FunctionCheck](ctx, c, name, "check", checkTimeout, struct{}{})
}

// TryFunction runs a function once for real, with its keys.
func (c *Client) TryFunction(ctx context.Context, name string, input json.RawMessage) (FunctionOutcome, error) {
	return onFunction[FunctionOutcome](ctx, c, name, "try", checkTimeout, TryFunctionRequest{Input: input})
}

// PublishFunction checks a draft and puts it in the configuration.
func (c *Client) PublishFunction(ctx context.Context, name string, confirm bool) (Revision, error) {
	return onFunction[Revision](ctx, c, name, "publish", checkTimeout, PublishFunctionRequest{Confirm: confirm})
}

// InstallLanguage downloads a language for the daemon alone.
func (c *Client) InstallLanguage(ctx context.Context, name string) (Acceptance, error) {
	path, err := resourcePath("languages", name)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c.patient(installTimeout), http.MethodPost, path+"/install", struct{}{}, MaxFunctionBytes)
}

func onFunction[T any](ctx context.Context, c *Client, name, action string, limit time.Duration, body any) (T, error) {
	path, err := resourcePath("functions", name)
	if err != nil {
		return *new(T), err
	}
	return call[T](ctx, c.patient(limit), http.MethodPost, path+"/"+action, body, MaxFunctionBytes)
}

// patient returns a client that waits longer for an answer.
func (c *Client) patient(limit time.Duration) *Client {
	patient, slow := *c, *c.http
	slow.Timeout = max(slow.Timeout, limit)
	patient.http = &slow
	return &patient
}
