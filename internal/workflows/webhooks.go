package workflows

// Who can reach the webhooks of a daemon. Without a reach nothing listens.
const (
	// ReachComputer accepts only what runs on the same computer.
	ReachComputer = "computer"
	// ReachNetwork accepts also the private network of the computer.
	ReachNetwork = "network"
	// ReachOutside accepts what a tunnel of the person brings from a public address.
	ReachOutside = "outside"

	// DefaultWebhookPort is the port of the webhooks when the manifest names none.
	DefaultWebhookPort = 8765
)

// Webhooks says how other programs can reach the webhook triggers.
type Webhooks struct {
	Reach string
	Port  int
	// PublicURL is the address of the tunnel, for ReachOutside.
	PublicURL string
}

// On reports whether the daemon listens for webhooks.
func (w Webhooks) On() bool { return w.Reach != "" }

// Widens reports whether w opens something that prior did not.
func (w Webhooks) Widens(prior Webhooks) bool { return w.On() && w != prior }
