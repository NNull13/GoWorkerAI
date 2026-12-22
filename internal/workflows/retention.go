package workflows

import "time"

// Defaults of the automatic prune, used when the manifest sets no retention.
const (
	DefaultRetentionMaxAge         = 720 * time.Hour
	DefaultRetentionMaxBytes int64 = 5 << 30
)

// Retention bounds the run data the hub prunes automatically. A zero limit is
// not applied, so zero for both turns automatic pruning off. It grants nothing,
// so Authority ignores it.
type Retention struct {
	MaxAge   time.Duration
	MaxBytes int64
}
