package sessions

import (
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestToolDescription(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		def  workflows.Tool
		want string
	}{
		{"code", workflows.Tool{Kind: "code", Description: "Adds the tax."}, "Adds the tax."},
		{"mail", workflows.Tool{Kind: "mail", Address: "a@b.c", Recipients: []string{"d@e.f", "@g.h"}}, "Sends a plain text mail from a@b.c. It may only go to: d@e.f, @g.h"},
		{"webhook", workflows.Tool{Kind: "webhook", Description: "Tells the team."}, "Tells the team.\nIt sends body to a webhook: a JSON object or list as it is, and any other text as {\"text\": body}."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := toolDescription(tt.def); got != tt.want {
				t.Errorf("description = %q, want %q", got, tt.want)
			}
		})
	}
}
