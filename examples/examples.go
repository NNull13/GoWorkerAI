// Package examples embeds the example manifests, whose workflows the command line offers
// as templates.
package examples

import "embed"

// Manifests holds every example manifest.
//
//go:embed *.yaml
var Manifests embed.FS
