package triggers

import (
	"strings"
	"testing"
)

func TestRenderTriggerMapping(t *testing.T) {
	fields, err := FireFields("req", []byte(`{"title":"ééééé","count":9223372036854775807,"yes":true}`))
	if err != nil {
		t.Fatal(err)
	}
	mapping, err := Compile(map[string]string{
		"text":   "{{.data.title}}",
		"helper": "{{.data.title | trunc 5}}",
		"count":  "{{.data.count}}",
		"yes":    "{{.data.yes}}",
	}, map[string]Field{
		"text": {Type: "string", MaxBytes: 6}, "helper": {Type: "string", MaxBytes: 20},
		"count": {Type: "integer"}, "yes": {Type: "boolean"},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := mapping.Render(fields)
	if err != nil || string(result) != `{"count":9223372036854775807,"helper":"é…","text":"é…","yes":true}` {
		t.Fatalf("Render = %s, %v", result, err)
	}
	delete(fields, "data")
	if _, err := mapping.Render(fields); err == nil || !strings.Contains(err.Error(), "map has no entry") {
		t.Fatalf("Render missing field = %v", err)
	}
}
