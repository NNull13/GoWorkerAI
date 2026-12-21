// Package mcp runs brokered MCP servers over newline-delimited JSON-RPC.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

// Runner maintains a server per task and catalog entry.
type Runner struct {
	mu      sync.Mutex
	servers map[string]*server
}
type server struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	in     *io.PipeWriter
	out    *bufio.Reader
	reader *io.PipeReader
	done   chan struct{}
	id     int
}

// Run starts the server lazily and calls one exposed tool.
func (r *Runner) Run(ctx context.Context, task string, def workflows.Tool, tool string, input json.RawMessage) ([]byte, bool, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	r.mu.Lock()
	if r.servers == nil {
		r.servers = make(map[string]*server)
	}
	key := task + "\x00" + def.Name
	s := r.servers[key]
	if s == nil {
		env := make([]string, 0, len(def.Env))
		for name, ref := range def.Env {
			source := strings.TrimPrefix(ref, "env:")
			value, ok := os.LookupEnv(source)
			if !ok {
				r.mu.Unlock()
				return nil, false, fmt.Errorf("environment variable %s is missing", source)
			}
			env = append(env, name+"="+value)
		}
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		procCtx, cancel := context.WithCancel(context.Background())
		s = &server{cancel: cancel, in: inW, reader: outR, out: bufio.NewReader(outR), done: make(chan struct{})}
		r.servers[key] = s
		go func() {
			defer close(s.done)
			defer outW.Close()
			defer inR.Close()
			_, _ = process.Run(procCtx, process.Spec{Argv: append([]string{def.Command}, def.Args...), Env: env, StdinReader: inR, Stdout: outW})
		}()
		s.mu.Lock()
		r.mu.Unlock()
		err := s.start(ctx, def)
		if err != nil {
			s.mu.Unlock()
			r.remove(key, s)
			return nil, false, err
		}
	} else {
		r.mu.Unlock()
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	if !slices.Contains(def.Expose, tool) {
		return nil, false, errors.New("tool is not exposed")
	}
	var result json.RawMessage
	if err := s.call(ctx, "tools/call", map[string]any{"name": tool, "arguments": input}, &result); err != nil {
		r.remove(key, s)
		return nil, false, err
	}
	return result, false, nil
}
func (s *server) start(ctx context.Context, def workflows.Tool) error {
	var init json.RawMessage
	if err := s.call(ctx, "initialize", map[string]any{"protocolVersion": def.ProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "goworker", "version": "1"}}, &init); err != nil {
		return err
	}
	if err := s.send(ctx, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		return err
	}
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := s.call(ctx, "tools/list", map[string]any{}, &list); err != nil {
		return err
	}
	for _, name := range def.Expose {
		found := false
		for _, t := range list.Tools {
			if t.Name == name {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("exposed tool %s is missing", name)
		}
	}
	return nil
}
func (s *server) send(ctx context.Context, v any) error {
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
		s.cancel()
		_ = s.in.Close()
		_ = s.reader.Close()
		return ctx.Err()
	}
}
func (s *server) call(ctx context.Context, method string, params any, result any) error {
	s.id++
	id := s.id
	if err := s.send(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	type response struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	ch := make(chan struct {
		value response
		err   error
	}, 1)
	go func() {
		for {
			line, err := readLine(s.out)
			if err != nil {
				ch <- struct {
					value response
					err   error
				}{err: err}
				return
			}
			var v response
			if err = json.Unmarshal(line, &v); err != nil {
				ch <- struct {
					value response
					err   error
				}{err: err}
				return
			}
			if v.ID == id {
				ch <- struct {
					value response
					err   error
				}{value: v}
				return
			}
		}
	}()
	select {
	case v := <-ch:
		if v.err != nil {
			return v.err
		}
		if v.value.JSONRPC != "2.0" || len(v.value.Error) > 0 || len(v.value.Result) == 0 {
			return errors.New("MCP request failed")
		}
		return json.Unmarshal(v.value.Result, result)
	case <-ctx.Done():
		s.cancel()
		_ = s.in.Close()
		_ = s.reader.Close()
		return ctx.Err()
	}
}
func (r *Runner) remove(key string, s *server) {
	r.mu.Lock()
	if r.servers[key] == s {
		delete(r.servers, key)
	}
	r.mu.Unlock()
	s.cancel()
	_ = s.in.Close()
	_ = s.reader.Close()
}

// Close stops all server processes belonging to a task.
func (r *Runner) Close(task string) {
	r.mu.Lock()
	var all []*server
	for key, s := range r.servers {
		if strings.HasPrefix(key, task+"\x00") {
			delete(r.servers, key)
			all = append(all, s)
		}
	}
	r.mu.Unlock()
	for _, s := range all {
		s.cancel()
		_ = s.in.Close()
		_ = s.reader.Close()
		<-s.done
	}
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
