package intake_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestSubmitSendReusesUnchangedItemsAcrossRounds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Specs: hubtest.Adapters(), StateDir: t.TempDir()})
	config := []byte(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"reader":{"adapter":"fake"}},
 "rails":{"budgets":{"children_per_objective":3}},"workflows":{
 "parent":{"projects":["repo"],"steps":[
 {"id":"split","type":"agent","profile":"reader","output":{"fields":[{"name":"tasks","type":"list","max_items":3,"fields":[{"name":"title","type":"string","max_bytes":16,"required":true}]}]}},
 {"id":"send","type":"workflow","workflow":"child","for_each":"split.tasks","with":{"summary":{"from":"item.title"}}}]},
 "child":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":16,"required":true}},"steps":[{"id":"answer","type":"agent","profile":"reader"}]}}}`)
	if _, err := h.Publish(ctx, config, "none", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Submit(ctx, storage.Request{Workflow: "parent", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	parent, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := h.ActiveCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	split, err := json.Marshal(workflows.StepEvidence{Step: "split", Handoff: true, Output: `{"tasks":[]}`})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Advance(ctx, parent.ID, parent.AttemptID, storage.StepCompletion{Evidence: split}); err != nil {
		t.Fatal(err)
	}
	step := cfg.Workflows["parent"].Steps[1]
	send := func(output string) []string {
		t.Helper()
		ids, err := h.Send(ctx, parent, cfg, step, map[string]workflows.StepEvidence{"split": {Step: "split", Handoff: true, Output: output}},
			func(tasks.SendBatch) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	first := send(`{"tasks":[{"title":"first"},{"title":"second"},{"title":"first"}]}`)
	next := send(`{"tasks":[{"title":"first"},{"title":"changed"}]}`)
	if len(first) != 2 || len(next) != 2 || next[0] != first[0] || next[1] == first[1] {
		t.Fatalf("first round %v, next round %v", first, next)
	}
	if all, err := db.Children(ctx, parent.ID); err != nil || !slices.Equal(all, []string{first[0], first[1], next[1]}) {
		t.Fatalf("all children = %v, %v", all, err)
	}
}
