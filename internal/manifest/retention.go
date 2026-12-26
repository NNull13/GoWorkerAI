package manifest

import (
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Retention bounds the run data the hub prunes automatically. A field left
// out takes its default; zero turns that limit off.
type Retention struct {
	MaxAge   *string `json:"max_age,omitempty" yaml:"max_age,omitempty"`
	MaxBytes *int    `json:"max_bytes,omitempty" yaml:"max_bytes,omitempty"`
	// BuildCacheMaxBytes is the limit of the build cache of each project.
	BuildCacheMaxBytes *int `json:"build_cache_max_bytes,omitempty" yaml:"build_cache_max_bytes,omitempty"`
}

// normalized returns a deep copy with the age in canonical form.
func (r *Retention) normalized() *Retention {
	if r == nil {
		return nil
	}
	var n Retention
	if r.MaxAge != nil {
		n.MaxAge = new(*r.MaxAge)
		if *r.MaxAge != "" {
			n.MaxAge = new(normalizeDuration(*r.MaxAge, 0))
		}
	}
	if r.MaxBytes != nil {
		n.MaxBytes = new(*r.MaxBytes)
	}
	if r.BuildCacheMaxBytes != nil {
		n.BuildCacheMaxBytes = new(*r.BuildCacheMaxBytes)
	}
	return &n
}

func (r *Retention) validate(errs *Errors) {
	if r == nil {
		return
	}
	if r.MaxAge != nil {
		d, err := time.ParseDuration(*r.MaxAge)
		switch {
		case err != nil:
			errs.add(CodeInvalidDuration, "retention.max_age", "invalid duration %q", *r.MaxAge)
		case d < 0:
			errs.add(CodeInvalidDuration, "retention.max_age", "duration %s must not be negative", d)
		}
	}
	if r.MaxBytes != nil && *r.MaxBytes < 0 {
		errs.add(CodeInvalidValue, "retention.max_bytes", "must not be negative")
	}
	if r.BuildCacheMaxBytes != nil && *r.BuildCacheMaxBytes < 0 {
		errs.add(CodeInvalidValue, "retention.build_cache_max_bytes", "must not be negative")
	}
}

// domain maps a level, filling the fields it leaves out with the defaults.
func (r *Retention) domain() (workflows.Retention, error) {
	d := workflows.Retention{
		MaxAge: workflows.DefaultRetentionMaxAge, MaxBytes: workflows.DefaultRetentionMaxBytes,
		BuildCacheMaxBytes: workflows.DefaultBuildCacheMaxBytes,
	}
	if r == nil {
		return d, nil
	}
	if r.MaxAge != nil {
		age, err := time.ParseDuration(*r.MaxAge)
		if err != nil {
			return workflows.Retention{}, fmt.Errorf("config: retention.max_age: %w", err)
		}
		d.MaxAge = age
	}
	if r.MaxBytes != nil {
		d.MaxBytes = int64(*r.MaxBytes)
	}
	if r.BuildCacheMaxBytes != nil {
		d.BuildCacheMaxBytes = int64(*r.BuildCacheMaxBytes)
	}
	return d, nil
}
