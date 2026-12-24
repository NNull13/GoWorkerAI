package manifest

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestWebhooksValidate(t *testing.T) {
	t.Parallel()
	const tunnel = "https://name.example.com"
	for _, tt := range []struct {
		name     string
		webhooks Webhooks
		wantPath string
	}{
		{"computer", Webhooks{Reach: "computer"}, ""},
		{"network with a port", Webhooks{Reach: "network", Port: 9000}, ""},
		{"outside", Webhooks{Reach: "outside", PublicURL: tunnel}, ""},
		{"outside with a port", Webhooks{Reach: "outside", PublicURL: tunnel + ":8443/"}, ""},
		{"no reach", Webhooks{}, "webhooks.reach"},
		{"unknown reach", Webhooks{Reach: "everyone"}, "webhooks.reach"},
		{"a port of the system", Webhooks{Reach: "computer", Port: 443}, "webhooks.port"},
		{"no such port", Webhooks{Reach: "computer", Port: 65536}, "webhooks.port"},
		{"outside without address", Webhooks{Reach: "outside"}, "webhooks.public_url"},
		{"outside without encryption", Webhooks{Reach: "outside", PublicURL: "http://name.example.com"}, "webhooks.public_url"},
		{"an address with a path", Webhooks{Reach: "outside", PublicURL: tunnel + "/hooks"}, "webhooks.public_url"},
		{"an address with a user", Webhooks{Reach: "outside", PublicURL: "https://ana@name.example.com"}, "webhooks.public_url"},
		{"an address without a host", Webhooks{Reach: "outside", PublicURL: "https://"}, "webhooks.public_url"},
		{"an address for nobody", Webhooks{Reach: "network", PublicURL: tunnel}, "webhooks.public_url"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig()
			c.Webhooks = &tt.webhooks
			err := c.Validate(testAdapters)
			if tt.wantPath != "" {
				requireCodeAt(t, err, CodeInvalidValue, tt.wantPath)
				return
			}
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestWebhooksCatalog(t *testing.T) {
	t.Parallel()
	c := validConfig()
	if data := mustCanonical(t, c); strings.Contains(string(data), "webhooks") {
		t.Fatalf("canonical form without webhooks contains them: %s", data)
	}
	c.Webhooks = &Webhooks{Reach: "outside", PublicURL: " https://name.example.com/ "}
	cat, _, err := ParseSnapshot(mustCanonical(t, c), testAdapters)
	if want := (workflows.Webhooks{Reach: "outside", Port: 8765, PublicURL: "https://name.example.com"}); err != nil || cat.Webhooks != want {
		t.Fatalf("Webhooks = %+v, %v, want %+v", cat.Webhooks, err, want)
	}
}
