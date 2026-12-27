package hubtest

import (
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
)

func TriggerConfig(definition string) []byte {
	config := strings.Replace(RunConfig, `"steps":[`, `"inputs":{"brief":{"type":"string","required":true,"max_bytes":64}},"steps":[`, 1)
	return []byte(`{"triggers":{"intake":` + definition + `},` + config[1:])
}

const MinuteTrigger = `{"source":"schedule","project":"repo","cron":"* * * * *","catch_up":"all",
	"target":{"workflow":"demo","inputs":{"brief":"{{.slot}}"}}}`

const ManualTrigger = `{"source":"fire","project":"repo","sample":{"title":"example"},
	"target":{"workflow":"demo","inputs":{"brief":"{{.data.title}}"}}}`

func NewTriggerHub(t *testing.T, db *sqlite.Store, now *time.Time, config string) *hub.Hub {
	t.Helper()
	h := hub.New(hub.Deps{Store: db, Specs: Adapters(), Now: func() time.Time { return *now }})
	if config != "" {
		if _, err := h.Publish(t.Context(), TriggerConfig(config), "none", true); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func PollTimes(t *testing.T, h *hub.Hub, n int) {
	t.Helper()
	for range n {
		if err := h.PollTriggers(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TaskInputs(t *testing.T, db *sqlite.Store) []string {
	t.Helper()
	items, err := db.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	inputs := make([]string, len(items))
	for i, item := range items {
		inputs[i] = string(item.Inputs)
	}
	return inputs
}
