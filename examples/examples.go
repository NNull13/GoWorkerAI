// Package examples embeds the example manifests for the tests that validate them.
package examples

import "embed"

// Manifests holds every example manifest.
//
//go:embed *.yaml
var Manifests embed.FS
