package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// maxListedText bounds each text a list keeps from a task's inputs.
const maxListedText = 256

func (s *server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	limit, before, err := taskListQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	page, err := s.reader.ListPage(r.Context(), limit, before)
	if err != nil {
		respond(w, nil, err)
		return
	}
	deliveries, err := s.reader.Deliveries(r.Context())
	if err != nil {
		respond(w, nil, err)
		return
	}
	value, err := wireTaskPage(page, deliveries)
	respond(w, value, err)
}

func taskListQuery(rawQuery string) (limit int, before string, err error) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return 0, "", err
	}
	for key, values := range query {
		switch key {
		case "limit", "before":
			if len(values) != 1 {
				return 0, "", fmt.Errorf("duplicate query parameter %q", key)
			}
		default:
			return 0, "", fmt.Errorf("unknown query parameter %q", key)
		}
	}
	limit = 200
	if query.Has("limit") {
		n, parseErr := strconv.ParseInt(query.Get("limit"), 10, 64)
		if parseErr != nil || n <= 0 {
			return 0, "", errors.New("limit must be a positive integer")
		}
		limit = int(min(n, 1000))
	}
	return limit, query.Get("before"), nil
}

// wireTaskPage lists a page of tasks. deliveries holds the last delivery event
// by task; only a finished one is listed.
func wireTaskPage(page storage.TaskPage, deliveries map[string]tasks.Event) (client.TaskPage, error) {
	result := client.TaskPage{Tasks: make([]client.Task, len(page.Tasks)), Next: page.Next}
	for i, value := range page.Tasks {
		item := wireTask(value)
		item.Inputs, item.InputsClipped = listedInputs(value.Inputs)
		item.Superseded = value.Superseded
		if event := deliveries[value.ID]; event.Kind == tasks.Delivered {
			var err error
			if item.Integration, err = delivery.ReadIntegration(event); err != nil {
				return client.TaskPage{}, err
			}
		}
		result.Tasks[i] = item
	}
	return result, nil
}

// listedInputs keeps the inputs a list names a task by: board_id, summary,
// and the first line of its main text, each clipped. It reports whether that
// leaves something out.
func listedInputs(raw json.RawMessage) (listed json.RawMessage, clipped bool) {
	var inputs map[string]any
	if json.Unmarshal(raw, &inputs) != nil {
		return json.RawMessage("{}"), true
	}
	kept := map[string]any{}
	for _, key := range []string{"board_id", "summary"} {
		if text, ok := inputs[key].(string); ok && strings.TrimSpace(text) != "" {
			kept[key] = clipText(text)
		}
	}
	if key, line := tasks.MainText(inputs); line != "" {
		kept[key] = clipText(line)
	}
	listed, _ = json.Marshal(kept)
	return listed, !reflect.DeepEqual(kept, inputs)
}

// clipText cuts text to maxListedText bytes on a character boundary and marks the cut.
func clipText(text string) string {
	if len(text) <= maxListedText {
		return text
	}
	cut := maxListedText
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}
