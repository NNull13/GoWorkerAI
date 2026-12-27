package main

import (
	"context"
	"log"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type lifecycle interface {
	ServiceStartup(context.Context, application.ServiceOptions) error
	ServiceShutdown() error
}

// optionalService keeps a system service that fails to start from stopping the
// app: macOS offers notifications only to a bundled app, for example.
type optionalService struct {
	inner lifecycle
	ready atomic.Bool
}

// ServiceStartup starts the wrapped service and logs why it is unavailable.
func (o *optionalService) ServiceStartup(ctx context.Context, options application.ServiceOptions) error { //nolint:unparam // Wails defines the signature
	if err := o.inner.ServiceStartup(ctx, options); err != nil {
		log.Printf("system service unavailable: %v", err)
		return nil
	}
	o.ready.Store(true)
	return nil
}

// ServiceShutdown stops the wrapped service if it started.
func (o *optionalService) ServiceShutdown() error {
	if !o.ready.Load() {
		return nil
	}
	return o.inner.ServiceShutdown()
}
