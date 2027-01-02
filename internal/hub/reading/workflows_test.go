package reading_test

import (
	"encoding/json"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
)

func TestWorkflowsSayWhatTheyDo(t *testing.T) {
	t.Parallel()
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), StateDir: t.TempDir(), Specs: hubtest.Adapters()})
	if list, err := h.Workflows(t.Context()); err != nil || list.Workflows == nil || len(list.Workflows) != 0 {
		t.Fatalf("without a configuration = %+v, %v", list, err)
	}
	hubtest.PublishConfig(t, h, `{"apiVersion":"goworker/v1",
		"projects":{"shop":{"root":"/shop"}},
		"profiles":{"reader":{"adapter":"fake"},"dev":{"adapter":"fake","access":"edit"}},
		"workflows":{
			"reply":{"description":"Answers a customer.","projects":["shop"],
				"inputs":{"mail":{"type":"string","required":true,"max_bytes":4000,"description":"The whole mail."},"urgent":{"type":"boolean"}},
				"steps":[{"id":"write","type":"agent","profile":"reader","asks":true,"output":{"fields":[{"name":"answer","type":"string","required":true,"max_bytes":2000}]}}]},
			"build":{"projects":["shop"],"steps":[{"id":"code","type":"agent","profile":"dev"},{"id":"ok","type":"approval","of":["code"]}]}}}`)
	list, err := h.Workflows(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(list.Workflows)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"build","projects":["shop"],"inputs":[],"returns":[],"changes_files":true,"actions":[],"needs_person":true},` +
		`{"name":"reply","description":"Answers a customer.","projects":["shop"],"inputs":[{"name":"mail","description":"The whole mail.","type":"string","required":true,"max_bytes":4000},{"name":"urgent","type":"boolean"}],` +
		`"returns":[{"name":"answer","type":"string","required":true,"max_bytes":2000}],"changes_files":false,"actions":[],"needs_person":false}]`
	if string(got) != want {
		t.Errorf("workflows = %s\nwant %s", got, want)
	}
}
