package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

// startKeepAwake starts the macOS-only poller and returns its shutdown function.
func startKeepAwake(ctx context.Context, needed func(context.Context) (bool, error)) func() {
	if runtime.GOOS != "darwin" {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		runKeepAwake(ctx, ticker.C, needed, holdSystemAwake, log.Writer())
	}()
	return func() {
		cancel()
		<-done
	}
}

func runKeepAwake(ctx context.Context, ticks <-chan time.Time, needed func(context.Context) (bool, error), hold func(context.Context) error, diagnostics io.Writer) {
	var done <-chan error
	var cancel context.CancelFunc
	var helperFailed, statusFailed bool

	release := func() bool {
		if done == nil {
			return true
		}
		cancel()
		err := <-done
		done = nil
		if errors.Is(err, process.ErrUncertain) {
			// Reacquiring could leave two assertions outstanding.
			fmt.Fprintln(diagnostics, "keep awake: could not verify caffeinate termination")
			return false
		}
		return true
	}
	defer release()

	for ctx.Err() == nil {
		want, err := needed(ctx)
		if ctx.Err() != nil {
			return
		}
		switch {
		case err != nil:
			if !statusFailed {
				fmt.Fprintf(diagnostics, "keep awake: could not read work status: %q\n", process.Clip(err.Error(), 256))
			}
			statusFailed = true
		case !want:
			statusFailed, helperFailed = false, false
			if !release() {
				return
			}
		default:
			statusFailed = false
			select {
			case err := <-done:
				cancel()
				done = nil
				if errors.Is(err, process.ErrUncertain) {
					fmt.Fprintln(diagnostics, "keep awake: could not verify caffeinate termination")
					return
				}
				if !helperFailed {
					if err == nil {
						err = errors.New("unexpected exit")
					}
					fmt.Fprintf(diagnostics, "keep awake: caffeinate stopped: %q\n", process.Clip(err.Error(), 256))
					helperFailed = true
				}
			default:
			}
			if done == nil {
				done, cancel = startAwakeHold(ctx, hold)
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

func startAwakeHold(ctx context.Context, hold func(context.Context) error) (<-chan error, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- hold(ctx) }()
	return done, cancel
}

func holdSystemAwake(ctx context.Context) error {
	// -i prevents idle sleep, on battery too. -w also drops the assertion if
	// the daemon exits before it can shut down the helper itself.
	outcome, err := process.Run(ctx, process.Spec{
		Argv: []string{"/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid())},
	})
	if err != nil {
		return err
	}
	if err := outcome.Err(); err != nil {
		return err
	}
	return errors.New(outcome.Status())
}
