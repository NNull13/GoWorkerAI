package manifest

import (
	"net/url"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// minWebhookPort is the first port that a user can open without privileges.
const minWebhookPort = 1024

// Webhooks opens a port for the webhook triggers. Without it nothing listens.
type Webhooks struct {
	Reach     string `json:"reach" yaml:"reach"`
	Port      int    `json:"port,omitempty" yaml:"port,omitempty"`
	PublicURL string `json:"public_url,omitempty" yaml:"public_url,omitempty"`
}

// normalized returns a copy with the default port and the address without a
// final slash.
func (w *Webhooks) normalized() *Webhooks {
	if w == nil {
		return nil
	}
	n := *w
	if n.Port == 0 {
		n.Port = workflows.DefaultWebhookPort
	}
	n.PublicURL = strings.TrimSuffix(strings.TrimSpace(n.PublicURL), "/")
	return &n
}

func (w *Webhooks) validate(errs *Errors) {
	if w == nil {
		return
	}
	switch w.Reach {
	case workflows.ReachComputer, workflows.ReachNetwork, workflows.ReachOutside:
	default:
		errs.add(CodeInvalidValue, "webhooks.reach", "reach must be computer, network, or outside")
	}
	if w.Port < minWebhookPort || w.Port > 65535 {
		errs.add(CodeInvalidValue, "webhooks.port", "port must be %d to 65535", minWebhookPort)
	}
	outside := w.Reach == workflows.ReachOutside
	switch {
	case !outside && w.PublicURL != "":
		errs.add(CodeInvalidValue, "webhooks.public_url", "public_url is only supported with reach outside")
	case outside && !publicAddress(w.PublicURL):
		errs.add(CodeInvalidValue, "webhooks.public_url", "public_url must be the https address of your tunnel, such as https://name.example.com")
	}
}

// publicAddress reports whether text is an https address with only a host.
func publicAddress(text string) bool {
	address, err := url.Parse(text)
	return err == nil && address.Scheme == "https" && address.Hostname() != "" && text == "https://"+address.Host
}

func (w *Webhooks) domain() workflows.Webhooks {
	if w == nil {
		return workflows.Webhooks{}
	}
	return workflows.Webhooks{Reach: w.Reach, Port: w.Port, PublicURL: w.PublicURL}
}
