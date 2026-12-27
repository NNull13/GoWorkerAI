package triggering

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

// The title of an item comes from outside and shows in terminals and lists.
func TestItemTitleIsOneShortSafeLine(t *testing.T) {
	for _, tt := range []struct {
		item triggers.Item
		want string
	}{
		{triggers.Item{Key: "k"}, ""},
		{triggers.Item{Title: "an  invoice\r\n\x1b[31mred", By: "ana@example.com"}, "an invoice [31mred"},
		{triggers.Item{Title: "exe.\u202egpj"}, "exe. gpj"},
		{triggers.Item{By: "ana@example.com"}, "ana@example.com"},
	} {
		if got := itemTitle(tt.item); got != tt.want {
			t.Errorf("itemTitle(%+v) = %q, want %q", tt.item, got, tt.want)
		}
	}
	if got := itemTitle(triggers.Item{Title: strings.Repeat("ñ", 500)}); len(got) > maxTriggerTitle || !utf8.ValidString(got) {
		t.Errorf("a long title has %d bytes", len(got))
	}
}
