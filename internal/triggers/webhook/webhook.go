package webhook

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"mime"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/fire"
)

// maxEvent bounds the name that a sender gives to what happened.
const maxEvent = 100

var errText = errors.New("the body must be UTF-8 text")

// titles are the fields that tell a person what a request is about.
var titles = []string{"title", "subject", "summary", "name", "message", "text"}

// Item describes a request. A JSON object or a form gives its fields as
// data; any body is there as text. The event is what the sender says happened.
func Item(key, contentType, event string, body []byte) (triggers.Item, error) {
	if !utf8.Valid(body) {
		return triggers.Item{}, errText
	}
	text := strings.TrimSpace(string(body))
	data := make(map[string]any)
	kind, _, err := mime.ParseMediaType(contentType)
	switch {
	case err == nil && kind == "application/x-www-form-urlencoded":
		form, err := url.ParseQuery(text)
		if err != nil {
			return triggers.Item{}, errors.New("the form is not valid")
		}
		for name := range form {
			data[name] = form.Get(name)
		}
	case strings.HasPrefix(text, "{"):
		fields, err := fire.Fields(key, json.RawMessage(text))
		if err == nil {
			data, _ = fields["data"].(map[string]any)
		} else if kind == "application/json" {
			return triggers.Item{}, err
		}
	}
	return newItem(key, event, text, data), nil
}

// Sample returns the item of a representative request, to validate
// input templates and to show what they give. Nobody sent it.
func Sample(data map[string]any) (triggers.Item, error) {
	body := []byte("Example")
	if data != nil {
		var err error
		if body, err = json.Marshal(data); err != nil {
			return triggers.Item{}, err
		}
	}
	item, err := Item("example", "", "example", body)
	item.By = ""
	return item, err
}

// titleOf looks at the fields and then inside them, where GitHub has the
// title of an issue.
func titleOf(data map[string]any) string {
	for _, name := range titles {
		if value, ok := data[name].(string); ok && strings.TrimSpace(value) != "" {
			return value
		}
	}
	for _, name := range slices.Sorted(maps.Keys(data)) {
		if inner, ok := data[name].(map[string]any); ok {
			if value, ok := inner["title"].(string); ok && strings.TrimSpace(value) != "" {
				return value
			}
		}
	}
	return ""
}

func newItem(key, event, text string, data map[string]any) triggers.Item {
	title, _, _ := strings.Cut(strings.TrimSpace(cmp.Or(titleOf(data), text)), "\n")
	event = triggers.Trunc(maxEvent, event)
	return triggers.Item{Key: key, Title: triggers.Trunc(triggers.MaxTitle, title), By: event, Fields: map[string]any{"data": data, "text": text, "event": event}}
}
