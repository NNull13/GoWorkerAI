package main

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// fakeWindow is a small stand-in for the page: elements that keep their children, their
// text and their listeners, found by id, and the stubs that the views call around them.
const fakeWindow = `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

function makeWindow() {
  const registry = {};
  const focused = [];
  class FakeNode {
    constructor(tag) {
      this.tag = tag;
      this.children = [];
      this.dataset = {};
      this.style = { setProperty() {} };
      this.listeners = {};
      this.attributes = {};
      this.value = "";
      this.className = "";
      this.textContent = "";
      this.hidden = false;
    }
    set id(value) {
      this._id = value;
      registry[value] = this;
    }
    get id() { return this._id; }
    append(...nodes) { this.children.push(...nodes); }
    contains(node) { return this === node || this.children.some((child) => child.contains?.(node)); }
    replaceChildren(...nodes) { this.children = nodes; }
    hasChildNodes() { return this.children.length > 0; }
    setAttribute(name, value) { this.attributes[name] = value; }
    removeAttribute(name) { delete this.attributes[name]; }
    addEventListener(name, listener) { this.listeners[name] = listener; }
    dispatchEvent(event) { this.listeners[event.type]?.(event); }
    focus() { focused.push(this); }
    close() {}
  }
  const $ = (id) => registry[id] ??= new FakeNode(id);
  const calls = [];
  const context = vm.createContext({
    document: { createElement: (tag) => new FakeNode(tag), createElementNS: (_, tag) => new FakeNode(tag), querySelectorAll: () => [] },
    $, calls, focused, FakeNode, structuredClone, setTimeout: () => 0, clearTimeout: () => {},
    t: (key, params) => key + (params ? JSON.stringify(params) : ""),
    tn: (key) => key,
    has: () => false,
    formatNumber: String, formatDate: String, formatUTC: String,
    statusTones: {},
    setFeedback: () => {},
    errorText: () => "failed",
    inputLabelText: (name) => name,
    taskEvents: new Map(),
  });
  return { context, $, calls, focused };
}

function load(context, ...files) {
  for (const file of files) vm.runInContext(fs.readFileSync(file, "utf8"), context);
}
`

// runNode runs script with node, passing the absolute paths of the frontend files as arguments.
func runNode(t *testing.T, script string, files ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	args := []string{"-e", script}
	for _, file := range files {
		var path string
		path, err = filepath.Abs(filepath.Join("frontend", file))
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, path)
	}
	out, err := exec.CommandContext(t.Context(), node, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("frontend script failed: %v\n%s", err, out)
	}
}

// buildGoworker builds the daemon binary so a test can run its manifest validation.
func buildGoworker(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "goworker")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./cmd/goworker")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	return binary
}
