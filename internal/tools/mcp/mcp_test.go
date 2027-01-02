package mcp

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type audit struct {
	calls   []tools.Call
	db      *sqlite.Store
	attempt string
}

func (a *audit) Record(_ context.Context, id string, c tools.Call) error {
	a.calls = append(a.calls, c)
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return a.db.RecordAgentEvents(context.Background(), id, a.attempt, []tasks.Event{{Kind: tasks.BrokerCall, Data: data}})
}

//go:embed testdata/fixture/main.go
var fixtureSource []byte

// buildFixture builds the MCP server in testdata and returns its path.
func buildFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	source, path := filepath.Join(dir, "main.go"), filepath.Join(dir, "fixture")
	if err := os.WriteFile(source, fixtureSource, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", path, source)
	cmd.Dir = dir // the build must not read the repository
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	return path
}

func TestBrokerFixture(t *testing.T) {
	path := buildFixture(t)
	const secret = "sentinel-secret-mcp-test"
	t.Setenv("SOURCE_SECRET", secret)
	def := workflows.Tool{Name: "server", Kind: "mcp", Command: path, ProtocolVersion: "2025-03-26", Mode: "brokered", Expose: []string{"echo"}, Env: map[string]string{"FIXTURE_SECRET": "env:SOURCE_SECRET"}, Timeout: time.Second * 10}
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rev, err := db.Publish(context.Background(), "none", []byte(`{}`), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Submit(context.Background(), rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a := &audit{db: db, attempt: task.AttemptID}
	r := &Runner{}
	b := tools.New(workflows.Catalog{Tools: []workflows.Tool{def}}, map[string]tools.Runner{"mcp": r}, a)
	defer b.Close(task.ID)
	req := tools.Request{TaskID: task.ID, Member: "member", Tool: "server.echo", Grants: []string{"server.*"}, Input: json.RawMessage(`{}`)}
	out, err := b.Call(context.Background(), req)
	if err != nil || !strings.Contains(string(out.Output), `"set":true`) {
		t.Fatalf("call %s %v", out.Output, err)
	}
	req.Grants = nil
	_, err = b.Call(context.Background(), req)
	if !errors.Is(err, tools.ErrNotGranted) || a.calls[len(a.calls)-1].Result != "denied" {
		t.Fatalf("denial %v %+v", err, a.calls)
	}
	deniedErr := err
	events, err := db.Events(context.Background(), task.ID, tasks.BrokerCall)
	if err != nil || len(events) != 2 {
		t.Fatalf("events: %v %v", events, err)
	}
	data, _ := json.Marshal(events)
	if strings.Contains(string(data), secret) || strings.Contains(deniedErr.Error(), secret) || strings.Contains(strings.Join(process.Environ(), "\n"), secret) {
		t.Fatal("secret leaked")
	}
}

func TestMissingExposedTool(t *testing.T) {
	path := buildFixture(t)
	r := &Runner{}
	defer r.Close("task")
	_, _, err := r.Run(context.Background(), "task", workflows.Tool{Command: path, Expose: []string{"absent"}}, "absent", json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("error: %v", err)
	}
}

func TestReadLineBoundsMessage(t *testing.T) {
	fits := strings.Repeat("x", maxResponseLine-1) + "\n"
	line, err := readLine(bufio.NewReader(strings.NewReader(fits + "next\n")))
	if err != nil || len(line) != maxResponseLine {
		t.Fatalf("message at the limit: len %d, %v", len(line), err)
	}
	_, err = readLine(bufio.NewReader(strings.NewReader(fits[:len(fits)-1] + "xx\n")))
	if !errors.Is(err, errResponseTooLarge) {
		t.Fatalf("message over the limit: %v", err)
	}
	_, err = readLine(bufio.NewReader(strings.NewReader(strings.Repeat("x", maxResponseLine+1))))
	if !errors.Is(err, errResponseTooLarge) {
		t.Fatalf("unterminated message over the limit: %v", err)
	}
}

func TestCallRejectsOversizedResponse(t *testing.T) {
	inR, inW := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, inR) }()
	outR, outW := io.Pipe()
	defer func() { _ = outW.Close() }()
	go func() { _, _ = outW.Write([]byte(strings.Repeat("x", maxResponseLine+64<<10))) }()
	s := &stdio{cancel: func() {}, in: inW, reader: outR, out: bufio.NewReader(outR), done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var result json.RawMessage
	if err := s.call(ctx, "tools/list", map[string]any{}, &result); !errors.Is(err, errResponseTooLarge) {
		t.Fatalf("call error = %v, want errResponseTooLarge", err)
	}
}

// TestCallSkipsOtherMessages feeds one call a server's standard output with
// lines that are not its response.
func TestCallSkipsOtherMessages(t *testing.T) {
	const response = `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`
	tests := []struct {
		name  string
		lines []string
	}{
		{"notification", []string{`{"jsonrpc":"2.0","method":"notifications/message","params":{}}`, response}},
		{"response for another id", []string{`{"jsonrpc":"2.0","id":7,"result":{}}`, response}},
		{"log line", []string{"listening on stdio", response}},
		{"blank line", []string{"", response}},
		{"request with a string id", []string{`{"jsonrpc":"2.0","id":"a","method":"ping"}`, response}},
		{"request with the same id", []string{`{"jsonrpc":"2.0","id":1,"method":"roots/list"}`, response}},
		{"null error", []string{`{"jsonrpc":"2.0","id":1,"result":{"ok":true},"error":null}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			defer func() { _ = outW.Close() }()
			go func() {
				_, _ = bufio.NewReader(inR).ReadString('\n')
				_, _ = outW.Write([]byte(strings.Join(tt.lines, "\n") + "\n"))
			}()
			s := &stdio{cancel: func() {}, in: inW, reader: outR, out: bufio.NewReader(outR), done: make(chan struct{})}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var result struct{ OK bool }
			if err := s.call(ctx, "tools/call", map[string]any{}, &result); err != nil || !result.OK {
				t.Fatalf("call: %v, result %+v", err, result)
			}
		})
	}
}

// TestWaitingCallSurvivesTimeoutOfEarlierCall checks that a call queued behind
// one that times out runs on a fresh server instead of the one just stopped.
func TestWaitingCallSurvivesTimeoutOfEarlierCall(t *testing.T) {
	path := buildFixture(t)
	r := &Runner{}
	defer r.Close("task")
	def := workflows.Tool{Name: "server", Command: path, Expose: []string{"echo"}}
	input := json.RawMessage(`{}`)
	if _, _, err := r.Run(context.Background(), "task", def, "echo", input); err != nil {
		t.Fatal(err)
	}
	key := "task\x00server"
	r.mu.Lock()
	s := r.servers[key]
	r.mu.Unlock()
	s.mu.Lock() // the earlier call is running
	result := make(chan error, 1)
	go func() {
		_, _, err := r.Run(context.Background(), "task", def, "echo", input)
		result <- err
	}()
	// Wait until the queued call is parked on s.mu, so remove cannot run first.
	buf := make([]byte, 1<<20)
	for {
		stack := string(buf[:runtime.Stack(buf, true)])
		if blockedInRun(stack) {
			break
		}
		runtime.Gosched()
	}
	r.remove(key, s) // the earlier call timed out
	s.mu.Unlock()
	if err := <-result; err != nil {
		t.Fatalf("queued call: %v", err)
	}
}

// blockedInRun reports whether some goroutine in the stack dump waits on a
// mutex inside Runner.Run.
func blockedInRun(stack string) bool {
	for _, g := range strings.Split(stack, "\n\n") {
		if strings.Contains(g, "(*Runner).Run") && strings.Contains(g, "Mutex") && strings.Contains(g, "Lock") {
			return true
		}
	}
	return false
}

// testSignature is a well-formed request signature for tests that call the store directly.
const testSignature = "0000000000000000000000000000000000000000000000000000000000000000"

// A local server that ends after it got the call may have done its work.
func TestLocalCallInDoubt(t *testing.T) {
	t.Parallel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_, _ = bufio.NewReader(inR).ReadString('\n')
		_ = outW.Close()
	}()
	s := &server{connection: &stdio{cancel: func() {}, in: inW, reader: outR, out: bufio.NewReader(outR), done: make(chan struct{})}}
	r := &Runner{servers: map[string]*server{"t_1\x00server": s}}
	if _, _, err := r.Run(t.Context(), "t_1", workflows.Tool{Name: "server", Kind: "mcp", Expose: []string{"echo"}}, "echo", json.RawMessage(`{}`)); !errors.Is(err, tools.ErrUncertain) {
		t.Errorf("error = %v, want uncertain", err)
	}
}
