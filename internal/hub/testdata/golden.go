// Package testdata shares the hub report golden with the tests that render it.
package testdata

import _ "embed"

// Report is the JSON shape of a task report.
//
//go:embed report.golden.json
var Report []byte
