package agents

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

func TestFromProcess(t *testing.T) {
	joined := errors.Join(process.ErrUncertain, fmt.Errorf("stopped: %w", context.Canceled))
	got := FromProcess(joined)
	if !errors.Is(got, ErrUncertain) || !errors.Is(got, process.ErrUncertain) || !errors.Is(got, context.Canceled) {
		t.Fatalf("translated error lost a match: %v", got)
	}
	if got.Error() != joined.Error() {
		t.Fatalf("message changed: %q", got)
	}
	plain := errors.New("plain")
	if !errors.Is(FromProcess(plain), plain) || FromProcess(nil) != nil {
		t.Fatal("non-uncertain errors must pass through")
	}
}

func TestQuotaError(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	err := fmt.Errorf("step: %w", &QuotaError{ResumeAt: at, Message: "try later"})
	var quota *QuotaError
	if !errors.Is(err, ErrQuota) || !errors.As(err, &quota) || !quota.ResumeAt.Equal(at) {
		t.Fatalf("quota error lost its identity: %v", err)
	}
	if got := quota.Error(); got != "provider usage limit reached: try later" {
		t.Fatalf("message = %q", got)
	}
	if got := (&QuotaError{}).Error(); got != ErrQuota.Error() {
		t.Fatalf("empty message = %q", got)
	}
	if errors.Is(errors.New("other"), ErrQuota) {
		t.Fatal("unrelated error matched ErrQuota")
	}
}

func TestLoginRequired(t *testing.T) {
	err := fmt.Errorf("step: %w", LoginRequired("Please run /login"))
	if !errors.Is(err, ErrLoginRequired) || errors.Is(err, ErrQuota) {
		t.Fatalf("login error lost its identity: %v", err)
	}
	if got := err.Error(); got != "step: provider login required: Please run /login" {
		t.Fatalf("message = %q", got)
	}
	if got := LoginRequired("").Error(); got != ErrLoginRequired.Error() {
		t.Fatalf("empty message gave %q, want the bare sentinel", got)
	}
}
