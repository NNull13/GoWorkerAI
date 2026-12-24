package workflows

import (
	"slices"
	"testing"
)

func TestWebhooksAuthorityChanges(t *testing.T) {
	t.Parallel()
	computer := Webhooks{Reach: ReachComputer, Port: DefaultWebhookPort}
	network := Webhooks{Reach: ReachNetwork, Port: DefaultWebhookPort}
	outside := Webhooks{Reach: ReachOutside, Port: DefaultWebhookPort, PublicURL: "https://name.example.com"}
	moved, renamed := computer, outside
	moved.Port++
	renamed.PublicURL = "https://other.example.com"
	for _, tt := range []struct {
		name        string
		prior, next Webhooks
		want        []string
	}{
		{"still off", Webhooks{}, Webhooks{}, nil},
		{"on", Webhooks{}, computer, []string{"webhooks/computer"}},
		{"the same", network, network, nil},
		{"to the network", computer, network, []string{"webhooks/network"}},
		{"to the outside", network, outside, []string{"webhooks/outside"}},
		{"another port", computer, moved, []string{"webhooks/computer"}},
		{"another address", outside, renamed, []string{"webhooks/outside"}},
		{"off", outside, Webhooks{}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := AuthorityChanges(Catalog{Webhooks: tt.prior}, Catalog{Webhooks: tt.next}); !slices.Equal(got, tt.want) {
				t.Fatalf("changes = %v, want %v", got, tt.want)
			}
		})
	}
}
