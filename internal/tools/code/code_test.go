package code

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

const goSend = `package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

type Input struct {
	To   string ` + "`json:\"to\"`" + `
	Mode string ` + "`json:\"mode,omitempty\"`" + `
}

type Output struct {
	ID string ` + "`json:\"id\"`" + `
}

func Run(in Input) (Output, error) {
	fmt.Println("sending to", in.To, os.Getenv("SEND_TOKEN"))
	switch in.Mode {
	case "error":
		return Output{}, errors.New("refused with " + os.Getenv("SEND_TOKEN"))
	case "panic":
		panic("oops")
	case "exit":
		os.Exit(3)
	case "slow":
		for {
		}
	case "long":
		return Output{ID: strings.Repeat("x", 100<<10)}, nil
	case "local":
		return Output{ID: "local"}, nil
	}
	req, _ := http.NewRequest("POST", "https://api.example.com/send", strings.NewReader("to="+in.To))
	req.Header.Set("Authorization", "Bearer "+os.Getenv("SEND_TOKEN"))
	res, err := (&http.Client{}).Do(req)
	if err != nil {
		return Output{}, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		return Output{}, fmt.Errorf("the service answered %d", res.StatusCode)
	}
	var out Output
	return out, json.Unmarshal(body, &out)
}
`

const pythonSend = `import json
import os
import sys
import urllib.error
import urllib.request
from dataclasses import dataclass


@dataclass
class Input:
    to: str
    mode: str = ""


@dataclass
class Output:
    id: str


def run(data: Input) -> Output:
    token = os.environ["SEND_TOKEN"]
    print("sending to", data.to, token)
    if data.mode == "error":
        raise ValueError("refused with " + token)
    if data.mode == "panic":
        raise ValueError("panic: oops")
    if data.mode == "exit":
        os._exit(3)
    if data.mode == "slow":
        while True:
            pass
    if data.mode == "long":
        return Output(id="x" * 100000)
    if data.mode == "local":
        return Output(id="local")
    req = urllib.request.Request("https://api.example.com/send", data=("to=" + data.to).encode(), method="POST")
    try:
        with urllib.request.urlopen(req) as res:
            return Output(id=json.load(res)["id"])
    except urllib.error.HTTPError as e:
        raise ValueError(f"the service answered {e.code}")
`

const key = "hunter2hunter2"

// newWorkshop shares the cache of the compiler with the tests, which saves
// building the standard library again.
func newWorkshop(t *testing.T) *Workshop {
	t.Helper()
	w := New(t.TempDir(), func(name string) (string, error) {
		if name != "send_token" {
			return "", errors.New("no secret " + name)
		}
		return key, nil
	})
	if out, err := exec.CommandContext(t.Context(), "go", "env", "GOCACHE").Output(); err == nil {
		w.Cache = strings.TrimSpace(string(out))
	}
	return w
}

func languages(t *testing.T, w *Workshop) map[string]string {
	t.Helper()
	sources := map[string]string{functions.Go: goSend, functions.Python: pythonSend}
	for _, l := range w.Languages(t.Context()) {
		if l.Path == "" {
			t.Logf("%s is not installed", l.Name)
			delete(sources, l.Name)
		}
	}
	return sources
}

func example(to, mode string) functions.Example {
	in := map[string]json.RawMessage{"to": json.RawMessage(`"` + to + `"`)}
	if mode != "" {
		in["mode"] = json.RawMessage(`"` + mode + `"`)
	}
	return functions.Example{Input: in}
}

// The examples of a function that acts outside send nothing, and never see a key.
func TestRehearsal(t *testing.T) {
	t.Parallel()
	w := newWorkshop(t)
	for language, source := range languages(t, w) {
		t.Run(language, func(t *testing.T) {
			t.Parallel()
			answered := example("ana", "")
			answered.Answer = &functions.Answer{Status: 200, Body: `{"id":"m1"}`}
			answered.Output = map[string]functions.Expect{"id": {Is: functions.Exactly, Value: json.RawMessage(`"m1"`)}}
			refused := example("ana", "")
			refused.Answer = &functions.Answer{Status: 401, Body: `{}`}
			refused.Fails, refused.Error = true, "answered 401"
			wrong := answered
			wrong.Output = map[string]functions.Expect{"id": {Is: functions.Exactly, Value: json.RawMessage(`"m2"`)}}
			report, err := w.Check(t.Context(), functions.Function{Language: language, Source: source, Outside: true, Examples: []functions.Example{answered, refused, wrong}})
			if err != nil || len(report.Problems) > 0 {
				t.Fatalf("report = %+v, %v", report, err)
			}
			for i, want := range []bool{true, true, false} {
				got := report.Examples[i]
				if got.Passed != want {
					t.Errorf("example %d = %+v", i, got)
				}
				if len(got.Outcome.Sent) != 1 || got.Outcome.Sent[0] != (functions.Sent{Method: "POST", URL: "https://api.example.com/send", Body: "to=ana"}) {
					t.Errorf("example %d sent %+v", i, got.Outcome.Sent)
				}
				if data, _ := json.Marshal(got); strings.Contains(string(data), key) || !strings.Contains(got.Outcome.Log, falseKey) {
					t.Errorf("example %d saw another key: %s", i, data)
				}
			}
			if report.Passes() {
				t.Error("a report with a wrong example passes")
			}
		})
	}
}

func TestTry(t *testing.T) {
	t.Parallel()
	w := newWorkshop(t)
	for language, source := range languages(t, w) {
		for _, tt := range []struct {
			mode, want string
			uncertain  bool
		}{
			{"local", "", false}, {"error", "refused with <SEND_TOKEN>", false}, {"panic", "panic: oops", false}, {"exit", "exit status 3 and no result", true},
			{"slow", "more than 1s", true}, {"long", "larger than 64 KiB", true},
		} {
			t.Run(language+"/"+tt.mode, func(t *testing.T) {
				t.Parallel()
				limit := 20 * time.Second
				if tt.mode == "slow" {
					limit = time.Second
				}
				got, err := w.Try(t.Context(), functions.Function{Language: language, Source: source}, json.RawMessage(`{"to":"ana","mode":"`+tt.mode+`"}`), limit)
				if err != nil {
					t.Fatal(err)
				}
				if tt.want == "" && (got.Error != "" || string(got.Output["id"]) != `"local"`) || !strings.Contains(got.Error, tt.want) || got.Uncertain != tt.uncertain {
					t.Errorf("outcome = %+v", got)
				}
				if strings.Contains(got.Log+got.Error, key) {
					t.Errorf("the key can be read in %+v", got)
				}
			})
		}
		if _, err := w.Try(t.Context(), functions.Function{Language: language, Source: source}, json.RawMessage(`{"to":1}`), time.Second); !errors.Is(err, tools.ErrInvalidInput) {
			t.Errorf("%s: another type: %v", language, err)
		}
	}
}

func TestCheckSaysWhereTheCodeIsWrong(t *testing.T) {
	t.Parallel()
	w := newWorkshop(t)
	for language, source := range languages(t, w) {
		broken := strings.Replace(source, `Output{ID: "local"}`, `Output{ID: missing}`, 1)
		line := 37
		if language == functions.Python {
			broken, line = strings.Replace(source, `os._exit(3)`, `os._exit(3`, 1), 28
		}
		report, err := w.Check(t.Context(), functions.Function{Language: language, Source: broken})
		if err != nil || len(report.Problems) == 0 {
			t.Fatalf("%s: report = %+v, %v", language, report, err)
		}
		if at := report.Problems[0].Line; at < line-1 || at > line+1 {
			t.Errorf("%s: problem = %+v, want it about line %d", language, report.Problems[0], line)
		}
	}
}

// A function with connections of its own cannot be rehearsed, so nothing runs.
func TestCheckSkipsWhatItCannotRehearse(t *testing.T) {
	t.Parallel()
	w := newWorkshop(t)
	source, ok := languages(t, w)[functions.Go]
	if !ok {
		t.Skip("Go is not installed")
	}
	source = strings.Replace(source, "&http.Client{}", "&http.Client{Transport: &http.Transport{}}", 1)
	report, err := w.Check(t.Context(), functions.Function{Language: functions.Go, Source: source, Outside: true, Examples: []functions.Example{example("ana", "")}})
	if err != nil || len(report.Examples) != 1 || !report.Examples[0].Skipped || !report.Passes() {
		t.Errorf("report = %+v, %v", report, err)
	}
}

// goCall trusts the certificate in its key. It does not use SSL_CERT_FILE, which
// macOS ignores in a module as old as the one of the tools, and it does not name a
// transport, because then the harness would not watch it.
const goCall = `package tool

import (
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

type Input struct {
	URL string ` + "`json:\"url\"`" + `
}

type Output struct{}

func init() {
	certificate, err := os.ReadFile(os.Getenv("TEST_CERTIFICATE"))
	if err != nil {
		panic(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certificate)
	os.Setenv("GODEBUG", "x509usefallbackroots=1")
	x509.SetFallbackRoots(roots)
}

func Run(in Input) (Output, error) {
	res, err := http.DefaultClient.Post(in.URL, "text/plain", strings.NewReader("hello"))
	if err != nil {
		return Output{}, fmt.Errorf("tell the channel: %w", err)
	}
	defer res.Body.Close()
	if _, err := io.ReadAll(res.Body); err != nil {
		return Output{}, fmt.Errorf("tell the channel: %w", err)
	}
	return Output{}, nil
}
`

const pythonCall = `import os
import urllib.request
from dataclasses import dataclass


@dataclass
class Input:
    url: str


@dataclass
class Output:
    pass


def run(data: Input) -> Output:
    os.environ["SSL_CERT_FILE"]  # says that the tool needs this key
    try:
        with urllib.request.urlopen(data.url, data=b"hello") as res:
            res.read()
    except Exception as e:
        raise ValueError("tell the channel")
    return Output()
`

// hangUp returns the address of a server that reads what comes first and closes.
func hangUp(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Read(make([]byte, 64<<10))
			_ = conn.Close()
		}
	}()
	return listener.Addr().String()
}

// The code returns the error of its request, which says if it was sent.
func TestTryKnowsABrokenConnection(t *testing.T) {
	t.Parallel()
	w := newWorkshop(t)
	var arrived sync.Map // The protocol of each POST, by the name of its test.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodPost {
			arrived.Store(r.URL.Query().Get("test"), r.Proto)
		}
		switch r.URL.Path {
		case "/body":
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
		case "/moved":
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusSeeOther)
			return
		}
		panic(http.ErrAbortHandler)
	})
	plain := httptest.NewServer(handler)
	t.Cleanup(plain.Close)
	// Go speaks HTTP/2 with this one, which resets the stream instead of closing.
	second := httptest.NewUnstartedServer(handler)
	second.EnableHTTP2 = true
	second.StartTLS()
	t.Cleanup(second.Close)
	certificate := filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(certificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: second.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Secrets = func(string) (string, error) { return certificate, nil }
	closed := httptest.NewServer(nil)
	closed.Close()
	silent := hangUp(t)

	sources := map[string]string{functions.Go: goCall, functions.Python: pythonCall}
	// The harness cannot watch a client of its own, so every failed request is in doubt.
	ownClient := strings.Replace(goCall, "http.DefaultClient", "(&http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}})", 1)
	for language := range languages(t, w) {
		for _, tt := range []struct {
			name, address string
			want          bool
			// proto is how Go sends the POST that arrives, if one does.
			proto string
		}{
			{"cut before the answer", plain.URL + "/?", true, "HTTP/1.1"},
			{"cut inside the answer", plain.URL + "/body?", true, "HTTP/1.1"},
			{"stream reset before the answer", second.URL + "/?", true, "HTTP/2.0"},
			{"stream reset inside the answer", second.URL + "/body?", true, "HTTP/2.0"},
			{"redirected to nobody", plain.URL + "/moved?to=" + closed.URL, true, "HTTP/1.1"},
			{"stream redirected to nobody", second.URL + "/moved?to=" + closed.URL, true, "HTTP/2.0"},
			{"redirected to a cut while it encrypts", plain.URL + "/moved?to=https://" + silent, true, "HTTP/1.1"},
			{"redirected without end", plain.URL + "/moved?to=/moved", true, "HTTP/1.1"},
			{"nobody listens", closed.URL + "/?", false, ""},
			{"cut while it encrypts", "https://" + silent + "/?", false, ""},
		} {
			run := func(name, source string, want bool) {
				t.Run(name+"/"+tt.name, func(t *testing.T) {
					t.Parallel()
					got, err := w.Try(t.Context(), functions.Function{Language: language, Source: source, Outside: true}, json.RawMessage(`{"url":"`+tt.address+"&test="+url.QueryEscape(t.Name())+`"}`), 20*time.Second)
					if err != nil || !strings.Contains(got.Error, "tell the channel") || got.Uncertain != want {
						t.Errorf("outcome = %+v, %v, want uncertain %t", got, err, want)
					}
					wantProto := tt.proto
					if language == functions.Python && wantProto != "" {
						wantProto = "HTTP/1.1"
					}
					if proto, _ := arrived.LoadOrStore(t.Name(), ""); proto != wantProto {
						t.Errorf("the POST arrived with %q, want %q", proto, wantProto)
					}
				})
			}
			run(language, sources[language], tt.want)
			if language == functions.Go {
				run("go with its own client", ownClient, true)
			}
		}
	}
}

// What cannot be written down comes after the code did its work.
func TestTryKnowsAResultThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	w := newWorkshop(t)
	sources := map[string]string{
		functions.Go: `package tool

import "math"

type Input struct{}

type Output struct {
	Price float64 ` + "`json:\"price\"`" + `
}

func Run(Input) (Output, error) { return Output{Price: math.NaN()}, nil }
`,
		functions.Python: `from dataclasses import dataclass


@dataclass
class Input:
    pass


@dataclass
class Output:
    price: float


def run(data: Input) -> Output:
    return Output(price=float("nan"))
`,
	}
	for language := range languages(t, w) {
		t.Run(language, func(t *testing.T) {
			t.Parallel()
			got, err := w.Try(t.Context(), functions.Function{Language: language, Source: sources[language], Outside: true}, json.RawMessage(`{}`), 20*time.Second)
			if err != nil || got.Error == "" || !got.Uncertain {
				t.Errorf("outcome = %+v, %v, want uncertain", got, err)
			}
		})
	}
}

const pythonMail = `import smtplib
from dataclasses import dataclass


@dataclass
class Input:
    port: int


@dataclass
class Output:
    pass


def run(data: Input) -> Output:
    with smtplib.SMTP("127.0.0.1", data.port) as server:
        server.sendmail("a@example.com", ["b@example.com"], "hello")
    return Output()
`

// A mail server that leaves after the connection was made may have taken the mail.
func TestTryKnowsABrokenMailConnection(t *testing.T) {
	t.Parallel()
	w := newWorkshop(t)
	if _, ok := languages(t, w)[functions.Python]; !ok {
		t.Skip("python is not installed")
	}
	for _, tt := range []struct {
		name string
		want bool
	}{{"refused", false}, {"cut", true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			if tt.want {
				go func() {
					if conn, err := listener.Accept(); err == nil {
						_ = conn.Close()
					}
				}()
			} else {
				_ = listener.Close()
			}
			input := fmt.Sprintf(`{"port":%d}`, listener.Addr().(*net.TCPAddr).Port)
			got, err := w.Try(t.Context(), functions.Function{Language: functions.Python, Source: pythonMail, Outside: true}, json.RawMessage(input), 20*time.Second)
			if err != nil || got.Error == "" || got.Uncertain != tt.want {
				t.Errorf("outcome = %+v, %v, want uncertain %t", got, err, tt.want)
			}
		})
	}
}
