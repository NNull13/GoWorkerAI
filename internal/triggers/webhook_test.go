package triggers

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestWebhookItem(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, contentType, body string
		title                   string
		data                    map[string]any
		wantErr                 string
	}{
		{name: "JSON", contentType: "application/json; charset=utf-8", body: ` {"title":"Invoice 7","total":{"usd":12}} `, title: "Invoice 7",
			data: map[string]any{"title": "Invoice 7", "total": map[string]any{"usd": json.Number("12")}}},
		{name: "JSON without its type", body: `{"subject":"Hi"}`, title: "Hi", data: map[string]any{"subject": "Hi"}},
		{name: "GitHub", body: `{"action":"opened","issue":{"title":"Wrong date"},"sender":{"title":"x"}}`, title: "Wrong date",
			data: map[string]any{"action": "opened", "issue": map[string]any{"title": "Wrong date"}, "sender": map[string]any{"title": "x"}}},
		{name: "form", contentType: "application/x-www-form-urlencoded", body: "name=Ana+P%C3%A9rez&name=Luis&note=", title: "Ana Pérez", data: map[string]any{"name": "Ana Pérez", "note": ""}},
		{name: "text", contentType: "text/plain", body: "\nCall Ana\nabout the invoice", title: "Call Ana", data: map[string]any{}},
		{name: "text that starts like JSON", contentType: "text/plain", body: "{draft} call Ana", title: "{draft} call Ana", data: map[string]any{}},
		{name: "a list", contentType: "application/json", body: `["a"]`, title: `["a"]`, data: map[string]any{}},
		{name: "empty", data: map[string]any{}},
		{name: "broken JSON", contentType: "application/json", body: `{"a":`, wantErr: "not valid JSON"},
		{name: "repeated field", contentType: "application/json", body: `{"a":1,"a":2}`, wantErr: "duplicate field"},
		{name: "broken form", contentType: "application/x-www-form-urlencoded", body: "a=%zz", wantErr: "form is not valid"},
		{name: "binary", body: "\xff\xfe", wantErr: "UTF-8"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			item, err := WebhookItem("k", tt.contentType, "push", []byte(tt.body))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || item.Key != "k" || item.Title != tt.title || item.By != "push" {
				t.Fatalf("item = %+v, %v, want the title %q", item, err, tt.title)
			}
			want := map[string]any{"data": tt.data, "text": strings.TrimSpace(tt.body), "event": "push"}
			if !reflect.DeepEqual(item.Fields, want) {
				t.Fatalf("fields = %#v, want %#v", item.Fields, want)
			}
		})
	}
}
