package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/storage"
)

// maxListedText bounds each text a list keeps from a task's inputs.
const maxListedText = 256

// mainTextKeys are the inputs a task is named by when it has no summary, in
// the order clients try them. Without a summary, any other text input follows
// in name order.
var mainTextKeys = []string{"brief", "issue", "title", "goal", "prompt", "request"}

func (s *server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	limit, before, err := taskListQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	page, err := s.reader.ListPage(r.Context(), limit, before)
	respond(w, wireTaskPage(page), err)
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

func wireTaskPage(page storage.TaskPage) client.TaskPage {
	result := client.TaskPage{Tasks: make([]client.Task, len(page.Tasks)), Next: page.Next}
	for i, value := range page.Tasks {
		item := wireTask(value)
		item.Inputs = listedInputs(value.Inputs)
		item.Superseded = value.Superseded
		result.Tasks[i] = item
	}
	return result
}

// listedInputs keeps the inputs a list names a task by: board_id, summary,
// and the first line of its main text, each clipped.
func listedInputs(raw json.RawMessage) json.RawMessage {
	var inputs map[string]any
	if json.Unmarshal(raw, &inputs) != nil {
		return json.RawMessage("{}")
	}
	kept := map[string]string{}
	for _, key := range []string{"board_id", "summary"} {
		if text, ok := inputs[key].(string); ok && strings.TrimSpace(text) != "" {
			kept[key] = clipText(text)
		}
	}
	others := make([]string, 0, len(inputs))
	for key := range inputs {
		if kept["summary"] == "" && key != "board_id" && !slices.Contains(mainTextKeys, key) {
			others = append(others, key)
		}
	}
	slices.Sort(others)
	for _, key := range slices.Concat(mainTextKeys, others) {
		if line := firstLine(inputs[key]); line != "" {
			kept[key] = clipText(line)
			break
		}
	}
	out, _ := json.Marshal(kept)
	return out
}

// firstLine returns the first non-blank line of a text input, or "" for any
// other value.
func firstLine(value any) string {
	text, _ := value.(string)
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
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
