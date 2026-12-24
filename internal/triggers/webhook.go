package triggers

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
)

// WebhookSource is the manifest name of the source of requests from other programs.
const WebhookSource = "webhook"

// maxWebhookEvent bounds the name that a sender gives to what happened.
const maxWebhookEvent = 100

var errWebhookText = errors.New("the body must be UTF-8 text")

// webhookTitles are the fields that tell a person what a request is about.
var webhookTitles = []string{"title", "subject", "summary", "name", "message", "text"}

// WebhookItem describes a request. A JSON object or a form gives its fields as
// data; any body is there as text. The event is what the sender says happened.
func WebhookItem(key, contentType, event string, body []byte) (Item, error) {
	if !utf8.Valid(body) {
		return Item{}, errWebhookText
	}
	text := strings.TrimSpace(string(body))
	data := make(map[string]any)
	kind, _, err := mime.ParseMediaType(contentType)
	switch {
	case err == nil && kind == "application/x-www-form-urlencoded":
		form, err := url.ParseQuery(text)
		if err != nil {
			return Item{}, errors.New("the form is not valid")
		}
		for name := range form {
			data[name] = form.Get(name)
		}
	case strings.HasPrefix(text, "{"):
		fields, err := FireFields(key, json.RawMessage(text))
		if err == nil {
			data, _ = fields["data"].(map[string]any)
		} else if kind == "application/json" {
			return Item{}, err
		}
	}
	return webhookItem(key, event, text, data), nil
}

// WebhookSample returns the item of a representative request, to validate
// input templates and to show what they give. Nobody sent it.
func WebhookSample(data map[string]any) (Item, error) {
	body := []byte("Example")
	if data != nil {
		var err error
		if body, err = json.Marshal(data); err != nil {
			return Item{}, err
		}
	}
	item, err := WebhookItem("example", "", "example", body)
	item.By = ""
	return item, err
}

// webhookTitle looks at the fields and then inside them, where GitHub has the
// title of an issue.
func webhookTitle(data map[string]any) string {
	for _, name := range webhookTitles {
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

func webhookItem(key, event, text string, data map[string]any) Item {
	title, _, _ := strings.Cut(strings.TrimSpace(cmp.Or(webhookTitle(data), text)), "\n")
	event = Trunc(maxWebhookEvent, event)
	return Item{Key: key, Title: Trunc(maxCommitTitle, title), By: event, Fields: map[string]any{"data": data, "text": text, "event": event}}
}
