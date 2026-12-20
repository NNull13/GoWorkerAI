package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

func TestToolManifestValidation(t *testing.T) {
	base := `{"name":"run","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object","properties":{"x":{"type":"string","maxLength":5}},"required":["x"],"additionalProperties":false},"effect":false,"env":{"TOKEN":"env:SOURCE"}}`
	cases := []struct {
		name, tool, grant string
		valid             bool
	}{
		{"valid script", base, "run", true}, {"valid hub", `{"name":"task.status","kind":"hub"}`, "task.status", true}, {"valid mcp", `{"name":"server","kind":"mcp","command":"/bin/server","protocol_version":"v1","mode":"direct","expose":["read"],"effect":false}`, "server.read", true},
		{"name", strings.Replace(base, `"run"`, `"UP"`, 1), "", false},
		{"unknown hub", `{"name":"task.nope","kind":"hub"}`, "", false},
		{"mcp path", `{"name":"s","kind":"mcp","command":"relative","protocol_version":"v","mode":"brokered","expose":["x"],"effect":false}`, "", false},
		{"missing schema", strings.Replace(base, `"input_schema":{"type":"object","properties":{"x":{"type":"string","maxLength":5}},"required":["x"],"additionalProperties":false},`, "", 1), "", false},
		{"bad schema root", strings.Replace(base, `"type":"object"`, `"type":"string"`, 1), "", false},
		{"invalid timeout", strings.TrimSuffix(base, "}") + `,"timeout":"soon"}`, "", false},
		{"mcp wildcard", `{"name":"server","kind":"mcp","command":"/bin/server","protocol_version":"v1","mode":"brokered","expose":["read"],"effect":false}`, "server.*", true}, {"kind", strings.Replace(base, `"script"`, `"other"`, 1), "", false}, {"path", strings.Replace(base, `/bin/echo`, `echo`, 1), "", false}, {"env", strings.Replace(base, `env:SOURCE`, `literal`, 1), "", false}, {"effect", strings.Replace(base, `,"effect":false`, ``, 1), "", false}, {"timeout", strings.TrimSuffix(base, "}") + `,"timeout":"11m"}`, "", false}, {"schema", strings.Replace(base, `"maxLength"`, `"pattern"`, 1), "", false}, {"grant", base, "missing", false}, {"mcp protocol", `{"name":"s","kind":"mcp","command":"/bin/x","mode":"brokered","expose":["x"],"effect":false}`, "", false}, {"mcp mode", `{"name":"s","kind":"mcp","command":"/bin/x","protocol_version":"v","mode":"other","expose":["x"],"effect":false}`, "", false}, {"mcp expose", `{"name":"s","kind":"mcp","command":"/bin/x","protocol_version":"v","mode":"brokered","effect":false}`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			grants := `[]`
			if tc.grant != "" {
				grants = `["` + tc.grant + `"]`
			}
			data := []byte(`{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake","tools":` + grants + `}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}},"tools":[` + tc.tool + `]}`)
			_, err := Parse(data, testAdapters)
			if (err == nil) != tc.valid {
				t.Fatalf("validation: %v", err)
			}

		})
	}
}

func TestToolDecodeSnapshot(t *testing.T) {
	data := []byte(`{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"dev":{"adapter":"fake","tools":["run"]}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"dev"}]}},"tools":[{"name":"run","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object"},"effect":false}]}`)
	cat, snapshot, err := ParseSnapshot(data, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Tools) != 1 || cat.Tools[0].Timeout.String() != "30s" || len(cat.Profiles["dev"].Tools) != 1 {
		t.Fatalf("catalog: %+v", cat)
	}
	restored, err := Parse(snapshot, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if workflows.ToolsDigest(restored.Tools) != workflows.ToolsDigest(cat.Tools) {
		t.Fatal("snapshot lost tool definition")
	}
}

func TestDirectMCPWarnings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	data := `{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake","tools":["server.read"]}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}},"tools":[{"name":"server","kind":"mcp","command":"/bin/server","protocol_version":"v1","mode":"direct","expose":["read"],"effect":false}]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	warnings, err := LoadWarnings(path, testAdapters)
	if err != nil || len(warnings) != 1 || warnings[0] != "direct MCP server server bypasses the broker: calls are not checked or audited by GoWorkerAI" {
		t.Fatalf("warnings %v, error %v", warnings, err)
	}
}
