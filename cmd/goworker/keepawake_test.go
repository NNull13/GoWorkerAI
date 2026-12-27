package main

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

func TestRunKeepAwakeLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ticks := make(chan time.Time)
		var want bool
		var statusErr error
		var started, released int
		var diagnostics bytes.Buffer

		go runKeepAwake(ctx, ticks, func(context.Context) (bool, error) {
			return want, statusErr
		}, func(ctx context.Context) error {
			started++
			<-ctx.Done()
			released++
			return ctx.Err()
		}, &diagnostics)

		check := func(wantStarted, wantReleased int) {
			t.Helper()
			synctest.Wait()
			if started != wantStarted || released != wantReleased {
				t.Fatalf("started = %d, released = %d, want %d and %d", started, released, wantStarted, wantReleased)
			}
		}
		tick := func() { ticks <- time.Now() }

		check(0, 0)
		want = true
		tick()
		check(1, 0)
		tick()
		check(1, 0)

		want = false
		statusErr = errors.New("status unavailable")
		tick()
		check(1, 0)
		tick()
		check(1, 0)
		if got := strings.Count(diagnostics.String(), "status unavailable"); got != 1 {
			t.Errorf("status failure logged %d times, want 1", got)
		}

		statusErr = nil
		tick()
		check(1, 1)
		tick()
		check(1, 1)

		want = true
		tick()
		check(2, 1)
		cancel()
		check(2, 2)
	})
}

func TestRunKeepAwakeRetriesAnExitedHelper(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ticks := make(chan time.Time)
		var calls int
		var diagnostics bytes.Buffer
		go runKeepAwake(ctx, ticks, func(context.Context) (bool, error) {
			return true, nil
		}, func(ctx context.Context) error {
			calls++
			if calls <= 2 {
				return errors.New("helper failed")
			}
			<-ctx.Done()
			return ctx.Err()
		}, &diagnostics)

		for want := 1; want <= 3; want++ {
			synctest.Wait()
			if calls != want {
				t.Fatalf("helper calls = %d, want %d", calls, want)
			}
			ticks <- time.Now()
		}
		synctest.Wait()
		if calls != 3 || strings.Count(diagnostics.String(), "helper failed") != 1 {
			t.Fatalf("helper calls = %d, diagnostics = %q", calls, diagnostics.String())
		}
	})
}

func TestRunKeepAwakeStopsAfterUncertainTermination(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ticks := make(chan time.Time)
		done := make(chan struct{})
		var calls int
		var diagnostics bytes.Buffer
		go func() {
			defer close(done)
			runKeepAwake(t.Context(), ticks, func(context.Context) (bool, error) {
				return true, nil
			}, func(context.Context) error {
				calls++
				return process.ErrUncertain
			}, &diagnostics)
		}()
		synctest.Wait()
		ticks <- time.Now()
		<-done
		if calls != 1 || !strings.Contains(diagnostics.String(), "could not verify caffeinate termination") {
			t.Fatalf("helper calls = %d, diagnostics = %q", calls, diagnostics.String())
		}
	})
}

func TestStartKeepAwakePollsOnlyOnDarwin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reads atomic.Int32
		stop := startKeepAwake(t.Context(), func(context.Context) (bool, error) {
			reads.Add(1)
			return false, nil
		})
		defer stop()

		var want int32
		if runtime.GOOS == "darwin" {
			want = 1
		}
		synctest.Wait()
		if reads.Load() != want {
			t.Fatalf("initial reads = %d, want %d", reads.Load(), want)
		}

		time.Sleep(time.Second)
		synctest.Wait()
		if reads.Load() != 2*want {
			t.Fatalf("reads after one second = %d, want %d", reads.Load(), 2*want)
		}

		stop()
		time.Sleep(time.Second)
		if reads.Load() != 2*want {
			t.Fatalf("reads after stop = %d, want %d", reads.Load(), 2*want)
		}
	})
}
