package code

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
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
		for _, tt := range []struct{ mode, want string }{
			{"local", ""}, {"error", "refused with <SEND_TOKEN>"}, {"panic", "panic: oops"}, {"exit", "exit status 3 and no result"},
			{"slow", "more than 1s"}, {"long", "larger than 64 KiB"},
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
				if tt.want == "" && (got.Error != "" || string(got.Output["id"]) != `"local"`) || !strings.Contains(got.Error, tt.want) {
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
