package workflows

import "testing"

func TestToolsDigestStableAndCanonical(t *testing.T) {
	a := []Tool{{Name: "x", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}, "b": map[string]any{"type": "boolean"}}}}}
	b := []Tool{{Name: "x", InputSchema: map[string]any{"properties": map[string]any{"b": map[string]any{"type": "boolean"}, "a": map[string]any{"type": "string"}}, "type": "object"}}}
	if ToolsDigest(a) != ToolsDigest(a) || ToolsDigest(a) != ToolsDigest(b) {
		t.Fatal("digest is not canonical")
	}
}
func TestToolChangesAuthority(t *testing.T) {
	c := Catalog{Projects: map[string]Project{"p": {}}, Workflows: map[string]Workflow{"w": {Projects: []string{"p"}}}, Tools: []Tool{{Name: "a", Kind: "script"}}}
	a, _ := Authority(c, "p", "w")
	c.Tools[0].Name = "b"
	b, _ := Authority(c, "p", "w")
	if a == b {
		t.Fatal("tool change did not change authority")
	}
}
