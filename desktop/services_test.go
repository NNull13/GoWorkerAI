package main

import (
	"context"
	"errors"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/NNull13/GoWorkerAI/desktop/internal/app"
)

type stubService struct {
	startErr error
	stopped  bool
}

func (s *stubService) ServiceStartup(context.Context, application.ServiceOptions) error {
	return s.startErr
}

func (s *stubService) ServiceShutdown() error {
	s.stopped = true
	return nil
}

func TestOptionalService(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		startErr error
		want     bool
	}{
		{"starts", nil, true},
		{"unavailable", errors.New("no bundle identifier"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			inner := &stubService{startErr: tt.startErr}
			service := &optionalService{inner: inner}
			if err := service.ServiceStartup(t.Context(), application.ServiceOptions{}); err != nil {
				t.Fatalf("ServiceStartup() = %v, want nil", err)
			}
			if err := service.ServiceShutdown(); err != nil {
				t.Fatal(err)
			}
			if service.ready.Load() != tt.want || inner.stopped != tt.want {
				t.Fatalf("ready = %v, stopped = %v, want %v", service.ready.Load(), inner.stopped, tt.want)
			}
		})
	}
}

func TestUnavailableNotifierRefuses(t *testing.T) {
	t.Parallel()
	system := newSystemNotifier()
	if err := system.Notify(app.Notice{}); !errors.Is(err, errUnavailable) {
		t.Fatalf("Notify() = %v", err)
	}
	if err := system.SetBadge(1); !errors.Is(err, errUnavailable) {
		t.Fatalf("SetBadge() = %v", err)
	}
}
