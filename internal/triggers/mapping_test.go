package triggers

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/fire"
)

func TestRenderTriggerMapping(t *testing.T) {
	fields, err := fire.Fields("req", []byte(`{"title":"ééééé","count":9223372036854775807,"yes":true,"amount":1000.50}`))
	if err != nil {
		t.Fatal(err)
	}
	mapping, err := Compile(map[string]string{
		"text":   "{{.data.title}}",
		"helper": "{{.data.title | trunc 5}}",
		"count":  "{{.data.count}}",
		"yes":    "{{.data.yes}}",
		"amount": " {{.data.amount}}\n",
	}, map[string]Field{
		"text": {Type: "string", MaxBytes: 6}, "helper": {Type: "string", MaxBytes: 20},
		"count": {Type: "integer"}, "yes": {Type: "boolean"}, "amount": {Type: "decimal"},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := mapping.Render(fields)
	if err != nil || string(result) != `{"amount":1000.5,"count":9223372036854775807,"helper":"é…","text":"é…","yes":true}` {
		t.Fatalf("Render = %s, %v", result, err)
	}
	for _, text := range []string{"1e3", "1,5", "", strings.Repeat("1", 65)} {
		number, err := Compile(map[string]string{"amount": text}, map[string]Field{"amount": {Type: "decimal"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := number.Render(nil); err == nil || !strings.Contains(err.Error(), "must render a number") {
			t.Errorf("amount %q: %v", text, err)
		}
	}
	delete(fields, "data")
	if _, err := mapping.Render(fields); err == nil || !strings.Contains(err.Error(), "map has no entry") {
		t.Fatalf("Render missing field = %v", err)
	}
}
