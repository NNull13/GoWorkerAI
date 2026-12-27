package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestFunctionsKeepWhatAPersonWrites(t *testing.T) {
	f := newTokenFixture(t)
	draft := client.FunctionDraft{
		Description: "Sends it", Language: "python", Outside: true, Unread: true,
		Source: "import os\nimport urllib.request\n\nclass Input:\n    to: str\nclass Output:\n    ok: bool\ndef run(data):\n    return os.environ[\"SEND_KEY\"]\n",
		Examples: []client.FunctionExample{
			{Input: map[string]json.RawMessage{"to": json.RawMessage(`"ana"`)}, Output: map[string]client.FunctionExpect{"ok": {Is: "exactly", Value: json.RawMessage("true")}}, Answer: &client.FunctionAnswer{Status: 200, Body: "{}"}},
			{Input: map[string]json.RawMessage{}, Fails: true, Error: "no"},
		},
	}
	body, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	if w := f.post("/functions/send", string(body), f.secret); w.Code != http.StatusForbidden {
		t.Errorf("a program wrote a tool: %d %s", w.Code, w.Body)
	}
	if w := f.post("/functions/send", string(body), testOperatorToken); w.Code != http.StatusOK {
		t.Fatalf("save = %d %s", w.Code, w.Body)
	}
	if err := f.hub.SetSecret(t.Context(), "send_key", "hunter2"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/functions", http.NoBody)
	r.Header.Set("Authorization", "Bearer "+testOperatorToken)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	var list client.FunctionList
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Functions) != 1 {
		t.Fatalf("list = %d %s", w.Code, w.Body)
	}
	got := list.Functions[0]
	if !reflect.DeepEqual(got.FunctionDraft, draft) {
		t.Errorf("draft = %+v, want %+v", got.FunctionDraft, draft)
	}
	want := client.Function{
		Name: "send", FunctionDraft: draft, Draft: true, Network: true, Rehearsable: true, Problems: []client.FunctionProblem{},
		Inputs: []client.FunctionField{{Name: "to", Type: "string"}}, Outputs: []client.FunctionField{{Name: "ok", Type: "boolean"}},
		Keys: []client.FunctionKey{{Name: "SEND_KEY", Secret: "send_key", Set: true}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("function = %+v, want %+v", got, want)
	}
}
