package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

// A tool comes back from its file as it was, and any other code comes in as it is.
func TestToolFiles(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
load(context, ...process.argv.slice(1));
const run = (code) => JSON.parse(vm.runInContext("JSON.stringify(" + code + ")", context));
for (const [kind, language] of [["whatsapp", "go"], ["blankPython", "python"]]) {
  context.tool = { language, source: run("toolSources." + kind), description: "Says \"hi\"\nin two lines", outside: true, examples: [{ input: { text: "*/ // #" }, output: { ok: { is: "any" } } }], secret: "never" };
  const text = run("toolFile(tool)");
  assert(!text.includes("never"));
  context.text = text;
  const { name, draft } = run('readToolFile("Send It (2).' + (language === "go" ? "go" : "py") + '", text)');
  assert.equal(name, "send_it_2");
  const { secret, ...tool } = context.tool;
  assert.deepEqual(draft, tool);
}
const plain = run('readToolFile("1-sum.go", "package tool\\r\\n// goworker:tool {no")');
assert.deepEqual(plain, { name: "sum", draft: { language: "go", source: "package tool\n// goworker:tool {no", description: "", outside: null, examples: [] } });
assert.equal(run('readToolFile("notes.txt", "")'), null);
assert.equal(run('readToolFile("Makefile", "")'), null);
`, "app/tool_templates.js")
}

// Every starting point in Go compiles, says what it returns in its example, and has its texts.
func TestToolStarts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runNode(t, fakeWindow+`
const dir = `+strconv.Quote(dir)+`;
const { context } = makeWindow();
load(context, ...process.argv.slice(1));
const { starts, sources } = JSON.parse(vm.runInContext("JSON.stringify({ starts: toolStarts, sources: toolSources })", context));
for (const [kind, start] of Object.entries(starts)) {
  fs.mkdirSync(dir + "/" + kind);
  fs.writeFileSync(dir + "/" + kind + "/tool.go", sources[start.source]);
  for (const name of Object.keys(start.examples[0].input)) assert(sources[start.source].includes('json:"' + name + '"'), kind + " has no " + name);
}
`, "app/tool_templates.js")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module starts\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(t.Context(), "go", "build", "./...")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Errorf("go build: %v\n%s", err, out)
	}
}
