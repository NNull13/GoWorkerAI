package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

var definition = workflows.Tool{Name: "chat", Kind: "webhook", Credential: "secret:chat"}

func runnerFor(address string) *Runner {
	return &Runner{Secrets: func(name string) (string, error) {
		if name != "chat" {
			return "", errors.New("no such secret")
		}
		return address, nil
	}}
}

func bodyInput(t *testing.T, body string) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPayload(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, host, body, want string }{
		{"text", "hooks.example.com", `It is "out"`, `{"text":"It is \"out\""}`},
		{"Discord", "discord.com", "Out", `{"content":"Out"}`},
		{"object", "discord.com", " {\"order\": 7}\n", `{"order": 7}`},
		{"list", "hooks.example.com", `[1]`, `[1]`},
		{"broken object", "hooks.example.com", `{order}`, `{"text":"{order}"}`},
		{"number", "hooks.example.com", `7`, `{"text":"7"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := string(payload(tt.host, tt.body)); got != tt.want {
				t.Errorf("payload = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-token"
	for _, tt := range []struct {
		name, body string
		status     int
		reply      string
		want       answer
	}{
		{"sent", "Out", 200, "ok\n", answer{Sent: true, Status: 200, Answer: "ok"}},
		{"no content", "Out", 204, "", answer{Sent: true, Status: 204}},
		{"refused", "Out", 404, "no hook " + secret, answer{Status: 404, Answer: "no hook [hidden]", Error: "HOST answered 404 Not Found: no hook [hidden]"}},
		{"redirect", "Out", 307, "", answer{Status: 307, Error: "HOST answered 307 Temporary Redirect"}},
		{"empty", " ", 200, "", answer{Error: "the body is empty"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got, _ := io.ReadAll(r.Body); r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || r.URL.Path != "/hooks/"+secret || string(got) != `{"text":"Out"}` {
					t.Errorf("request = %s %s %s", r.Method, r.URL, got)
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.reply)
			}))
			defer server.Close()
			out, _, err := runnerFor(server.URL+"/hooks/"+secret).Run(t.Context(), "t1", definition, "", bodyInput(t, tt.body))
			if err != nil {
				t.Fatal(err)
			}
			var got answer
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			got.Error = strings.ReplaceAll(got.Error, strings.TrimPrefix(server.URL, "http://"), "HOST")
			if got != tt.want {
				t.Errorf("answer = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestRunStopsAtTheLimit(t *testing.T) {
	t.Parallel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()
	runner := runnerFor(server.URL)
	var out []byte
	for range maxSends + 1 {
		var err error
		if out, _, err = runner.Run(t.Context(), "t1", definition, "", bodyInput(t, "Out")); err != nil {
			t.Fatal(err)
		}
	}
	if requests != maxSends || !strings.Contains(string(out), "the limit") {
		t.Errorf("%d requests, last answer %s", requests, out)
	}
}

func TestFailuresKeepTheAddress(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(nil)
	closed.Close()
	for _, tt := range []struct{ name, address, want string }{
		{"nobody listens", closed.URL + "/s3cr3t-token", "send to 127.0.0.1"},
		{"not an address", "s3cr3t-token", "must start with https://"},
		{"another scheme", "file:///s3cr3t-token", "must start with https://"},
		{"broken", "https://exa mple/s3cr3t-token", "must start with https://"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := runnerFor(tt.address).Run(t.Context(), "t1", definition, "", bodyInput(t, "Out"))
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("error = %v, want %q and no address", err, tt.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := runnerFor(closed.URL).Run(ctx, "t1", definition, "", bodyInput(t, "Out")); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want canceled", err)
	}
}

// The secret changes at every read, and each attempt still sends where it says.
func TestRunSendsToItsDestination(t *testing.T) {
	t.Parallel()
	var hosts []string
	got := make(chan string, 4)
	for range 4 {
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got <- r.Host }))
		t.Cleanup(server.Close)
		hosts = append(hosts, strings.TrimPrefix(server.URL, "http://"))
	}
	reads := 0
	runner := &Runner{Secrets: func(string) (string, error) {
		reads++
		return "http://" + hosts[reads-1], nil
	}}
	for attempt := range 2 {
		input := bodyInput(t, "Out")
		ctx, destination := runner.Destination(t.Context(), definition, input)
		if _, _, err := runner.Run(ctx, "t1", definition, "", input); err != nil {
			t.Fatal(err)
		}
		if destination != hosts[attempt] || len(got) != 1 || <-got != destination {
			t.Errorf("attempt %d says %s, and its request did not go there once", attempt, destination)
		}
	}
}

// An address that did not resolve is not read again, so nothing is sent unrecorded.
func TestRunKeepsTheFailureOfItsDestination(t *testing.T) {
	t.Parallel()
	reads := 0
	runner := &Runner{Secrets: func(string) (string, error) {
		reads++
		return "", errors.New("no such secret")
	}}
	input := bodyInput(t, "Out")
	ctx, destination := runner.Destination(t.Context(), definition, input)
	if _, _, err := runner.Run(ctx, "t1", definition, "", input); err == nil || destination != "" || reads != 1 {
		t.Errorf("destination %q, error %v, %d reads", destination, err, reads)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer server.Close()
	if err := runnerFor(server.URL).Check(t.Context(), definition); err != nil {
		t.Errorf("check: %v", err)
	}
	status = http.StatusForbidden
	if err := runnerFor(server.URL).Check(t.Context(), definition); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("check = %v, want the status", err)
	}
}

func TestShorten(t *testing.T) {
	t.Parallel()
	got := shorten("a" + strings.Repeat("ñ", maxAnswer))
	if want := "a" + strings.Repeat("ñ", maxAnswer/2-1) + "…"; got != want {
		t.Errorf("%d bytes, want %d", len(got), len(want))
	}
}

// Only a message that never left can be sent again without asking.
func TestRunSaysWhenTheMessageMayHaveArrived(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(nil)
	closed.Close()
	cut := func(answer string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.WriteString(conn, answer)
			_ = conn.Close()
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	for _, tt := range []struct {
		name, address string
		want          bool
	}{
		{"nobody listens", closed.URL, false},
		{"cut before the answer", cut(""), true},
		{"cut inside the answer", cut("HTTP/1.1 200 OK\r\nContent-"), true},
		{"cut inside a redirect", cut("HTTP/1.1 303 See Other\r\nLocation: /done\r\nContent-Length: 90\r\n\r\nsee"), true},
		{"cut inside the text of an answer", cut("HTTP/1.1 200 OK\r\nContent-Length: 90\r\n\r\nok"), true},
		{"cut inside the reason of a gateway", cut("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 90\r\n\r\nupstream"), true},
		{"cut past what is read of a gateway", cut("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 131072\r\n\r\n" + strings.Repeat("x", 80<<10)), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := runnerFor(tt.address+"/s3cr3t-token").Run(t.Context(), "t1", definition, "", bodyInput(t, "Out"))
			if err == nil || errors.Is(err, tools.ErrUncertain) != tt.want || strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("error = %v, want uncertain %t and no address", err, tt.want)
			}
		})
	}
}
