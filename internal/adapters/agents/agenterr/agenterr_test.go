package agenterr

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/runtime"
)

func TestFromProcess(t *testing.T) {
	joined := errors.Join(process.ErrUncertain, fmt.Errorf("stopped: %w", context.Canceled))
	got := FromProcess(joined)
	if !errors.Is(got, runtime.ErrUncertain) || !errors.Is(got, process.ErrUncertain) || !errors.Is(got, context.Canceled) {
		t.Fatalf("translated error lost a match: %v", got)
	}
	if got.Error() != joined.Error() {
		t.Fatalf("message changed: %q", got)
	}
	plain := errors.New("plain")
	if FromProcess(plain) != plain || FromProcess(nil) != nil {
		t.Fatal("non-uncertain errors must pass through")
	}
}
