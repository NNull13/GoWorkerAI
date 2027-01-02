package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

// stdio talks to a server that runs as a child process, one JSON message per line.
type stdio struct {
	cancel context.CancelFunc
	in     *io.PipeWriter
	out    *bufio.Reader
	reader *io.PipeReader
	done   chan struct{}
	id     int
}

func startStdio(argv, env []string) *stdio {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	s := &stdio{cancel: cancel, in: inW, reader: outR, out: bufio.NewReader(outR), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		defer func() {
			_ = inR.Close()
			_ = outW.Close()
		}()
		_, _ = process.Run(ctx, process.Spec{Argv: argv, Env: env, StdinReader: inR, Stdout: outW})
	}()
	return s
}

func (s *stdio) stop() {
	s.cancel()
	_ = s.in.Close()
	_ = s.reader.Close()
}

func (s *stdio) wait() { <-s.done }

func (s *stdio) notify(ctx context.Context, method string) error {
	return s.send(ctx, map[string]any{"jsonrpc": "2.0", "method": method})
}

func (s *stdio) send(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	done := make(chan error, 1)
	go func() { _, err := s.in.Write(b); done <- err }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		s.stop()
		return ctx.Err()
	}
}

func (s *stdio) call(ctx context.Context, method string, params, result any) error {
	s.id++
	id := s.id
	if err := s.send(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	type answer struct {
		value response
		err   error
	}
	ch := make(chan answer, 1)
	go func() {
		for {
			line, err := readLine(s.out)
			if err != nil {
				ch <- answer{err: err}
				return
			}
			// Log lines, notifications and server requests share the stream
			// with responses; only a message with our id and no method answers.
			var v response
			if json.Unmarshal(line, &v) == nil && v.answers(id) {
				ch <- answer{value: v}
				return
			}
		}
	}()
	select {
	case v := <-ch:
		if v.err != nil {
			return fmt.Errorf("%w: %w", errNoAnswer, v.err)
		}
		return v.value.decode(result)
	case <-ctx.Done():
		s.stop()
		return ctx.Err()
	}
}

// response is a JSON-RPC message of a server.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

func (r response) answers(id int) bool { return r.Method == "" && string(r.ID) == strconv.Itoa(id) }

func (r response) decode(result any) error {
	if r.JSONRPC != "2.0" || (len(r.Error) > 0 && string(r.Error) != "null") || len(r.Result) == 0 {
		return errors.New("MCP request failed")
	}
	return json.Unmarshal(r.Result, result)
}

// maxResponseLine bounds one JSON-RPC message from a brokered server, so a
// server that never sends a newline cannot grow daemon memory without limit.
const maxResponseLine = 4 << 20

// errResponseTooLarge reports a server message longer than maxResponseLine.
var errResponseTooLarge = errors.New("MCP response exceeds 4 MiB")

// readLine reads one newline-terminated message of at most maxResponseLine
// bytes, newline included.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > maxResponseLine {
			return nil, errResponseTooLarge
		}
		line = append(line, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}
