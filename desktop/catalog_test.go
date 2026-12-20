package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestActiveCatalogMapsWorkflowForm(t *testing.T) {
	dir := stubDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/config" {
			t.Errorf("unexpected route %s", r.URL.Path)
		}
		reply(w, 200, client.Revision{Data: []byte(`{
   "projects":{"repo":{"root":"/tmp/a repo"}},
   "profiles":{"unused":{"instructions":"keep outside the form"}},
   "workflows":{"fix":{"projects":["repo"],"inputs":{
    "issue":{"type":"string","required":true,"max_bytes":100},
    "priority":{"type":"integer","enum":["1","2"]},
    "dry_run":{"type":"boolean"},
    "mode":{"type":"string","max_bytes":4,"enum":["safe","fast"]}
   },"steps":[{"id":"verify","type":"check"}]}}
  }`)})
	}))
	b := newClientBackend(client.New(client.SocketPath(dir)), dir, "")
	cfg, err := b.config(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	form := cfg.Workflows["fix"]
	if len(form.Projects) != 1 || form.Projects[0] != "repo" || len(form.Inputs) != 4 ||
		form.Inputs["issue"].MaxBytes != 100 || !form.Inputs["issue"].Required ||
		form.Inputs["priority"].Type != "integer" || len(form.Inputs["priority"].Enum) != 2 ||
		form.Inputs["dry_run"].Type != "boolean" || form.Inputs["mode"].Enum[0] != "safe" ||
		form.Steps[0].Kind != "check" {
		t.Fatalf("form = %+v", form)
	}
	// The browser only receives the workflow form, not unrelated configuration.
	raw, err := json.Marshal(cfg.Workflows)
	if err != nil || !json.Valid(raw) || cfg.Projects["repo"].Root != "/tmp/a repo" {
		t.Fatalf("catalog = %+v, form JSON = %s, error = %v", cfg, raw, err)
	}
}

func TestCheckoutCommandQuotesShellArguments(t *testing.T) {
	if got := checkoutCommand("/tmp/team's project", "goworker/a"); got != `git -C '/tmp/team'\''s project' switch goworker/a` {
		t.Errorf("checkout = %q", got)
	}
	if got := checkoutCommand("", "goworker/a"); got != "git switch goworker/a" {
		t.Errorf("checkout without root = %q", got)
	}
}
