package main

import "testing"

// The colours never change the text, and an example of each kind of word gets its colour.
func TestCodeColours(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
load(context, ...process.argv.slice(1));
context.lines = [["func Run(in Input) string { // it's a \"note\"", "go"], ["\tname := \"a // b\" + os.Getenv(\"KEY\")", "go"], ["def run(data: Input) -> Output:  # done", "python"], ["", "go"], ["<script>alert(1)</script>", "python"]];
const coloured = JSON.parse(vm.runInContext("JSON.stringify(lines.map(([line, language]) => colourLine(line, language)))", context));
coloured.forEach((pieces, index) => assert.equal(pieces.map(([text]) => text).join(""), context.lines[index][0]));
const colour = (line, text) => coloured[line].find((piece) => piece[0] === text)?.[1];
assert.equal(colour(0, "func"), "word");
assert.equal(colour(0, "Run"), "call");
assert.equal(colour(0, "string"), "type");
assert.equal(colour(0, "// it's a \"note\""), "comment");
assert.equal(colour(1, "\"a // b\""), "text", "what is inside a text is not a comment");
assert.equal(colour(2, "# done"), "comment");
`, "app/ui.js", "app/code_editor.js")
}
