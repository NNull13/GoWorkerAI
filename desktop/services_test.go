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

// Every script runs in the order of the page without the help of a later one: a missing name there
// leaves the window empty.
func TestScriptsRunInTheOrderOfThePage(t *testing.T) {
	t.Parallel()
	runNode(t, `
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const root = path.dirname(process.argv[1]);
// Anything that a script asks of the page answers with something that it can call, read and set.
const page = () => new Proxy(function () {}, {
  get: (target, name) => {
    if (name === Symbol.toPrimitive) return () => "";
    if (name === Symbol.iterator) return function* () {};
    return target[name] ??= page();
  },
  set: (target, name, value) => { target[name] = value; return true; },
  apply: () => page(),
  construct: () => page(),
  getOwnPropertyDescriptor: (target, name) => Reflect.getOwnPropertyDescriptor(target, name),
});
const context = vm.createContext({
  document: page(), navigator: { platform: "", language: "en" }, localStorage: { getItem: () => null, setItem() {} },
  fetch: () => new Promise(() => {}), setInterval() {}, setTimeout() {}, clearTimeout() {}, addEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }), Notification: page(), Node: page(), CSS: page(), AbortController, URLSearchParams, URL, TextEncoder, structuredClone, console,
});
context.window = context.globalThis = vm.runInContext("this", context);
for (const [, src] of fs.readFileSync(process.argv[1], "utf8").matchAll(/<script defer src="([^"]+)"/g)) {
  vm.runInContext(fs.readFileSync(path.join(root, src), "utf8"), context, { filename: src });
}
vm.runInContext('patchChildren = () => {}; currentSnapshot = { hub: {}, tasks: [], approvals: [], workflows: {} }; renderCockpit()', context);
`, "index.html")
}
