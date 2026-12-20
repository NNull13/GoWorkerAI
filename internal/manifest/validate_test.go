package manifest

import (
	"errors"
	"fmt"
	"testing"
)

func TestValidateDispatchLimits(t *testing.T) {
	for _, limit := range []int{-1, 0, 65} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			c := validConfig()
			c.MaxSlots = &limit
			var e *Error
			if err := c.Validate(testAdapters); !errors.As(err, &e) || e.Code != CodeInvalidValue || e.Path != "max_slots" {
				t.Fatalf("max_slots error = %v", err)
			}
			c.MaxSlots = nil
			p := c.Projects["backend"]
			p.MaxParallel = &limit
			c.Projects["backend"] = p
			if err := c.Validate(testAdapters); !errors.As(err, &e) || e.Code != CodeInvalidValue || e.Path != "projects.backend.max_parallel" {
				t.Fatalf("max_parallel error = %v", err)
			}
		})
	}
}
