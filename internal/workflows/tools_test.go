package workflows

import "testing"

func TestToolsDigestStableAndCanonical(t *testing.T) {
	a := []Tool{{Name: "x", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}, "b": map[string]any{"type": "boolean"}}}}}
	b := []Tool{{Name: "x", InputSchema: map[string]any{"properties": map[string]any{"b": map[string]any{"type": "boolean"}, "a": map[string]any{"type": "string"}}, "type": "object"}}}
	if digest := ToolsDigest(a); digest != ToolsDigest(a) || digest != ToolsDigest(b) {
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

func TestSubmitGrantAndChildLimit(t *testing.T) {
	submit := Tool{Name: TaskSubmitTool, Kind: "hub", Workflows: []string{"build"}}
	c := Catalog{
		Profiles: map[string]Profile{"lead": {Tools: []string{TaskSubmitTool}}, "dev": {Tools: []string{"task.status"}}},
		Tools:    []Tool{{Name: "task.status", Kind: "hub"}, submit},
	}
	grant, ok := c.SubmitGrant("lead")
	if !ok || grant.Name != TaskSubmitTool || grant.ChildLimit() != DefaultMaxChildren {
		t.Fatalf("lead grant = %+v %v", grant, ok)
	}
	for _, profile := range []string{"dev", "missing"} {
		if _, ok := c.SubmitGrant(profile); ok {
			t.Fatalf("%s holds no task.submit grant", profile)
		}
	}
	c.Tools[1].Workflows = nil
	if _, ok := c.SubmitGrant("lead"); ok {
		t.Fatal("task.submit without workflows granted a launch")
	}
	if limit := (Tool{MaxChildren: 7}).ChildLimit(); limit != 7 {
		t.Fatalf("child limit = %d", limit)
	}
}
