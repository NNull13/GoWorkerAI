package manifest

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

func TestProfileLimits(t *testing.T) {
	turnAdapters := append(Adapters{}, testAdapters...)
	for i := range turnAdapters {
		if turnAdapters[i].Name == adapterCodex {
			turnAdapters[i].MaxTurns = true
		}
	}
	for _, tt := range []struct {
		name, field string
		adapters    Adapters
		code, key   string
	}{
		{"turns valid", `"max_turns": 40`, turnAdapters, "", ""},
		{"turns zero", `"max_turns": 0`, turnAdapters, CodeInvalidValue, "max_turns"},
		{"turns too many", `"max_turns": 501`, turnAdapters, CodeInvalidValue, "max_turns"},
		{"turns unsupported", `"max_turns": 40`, testAdapters, CodeUnsupported, "max_turns"},
		{"output valid", `"max_output_bytes": 1048576`, testAdapters, "", ""},
		{"output too small", `"max_output_bytes": 1023`, testAdapters, CodeInvalidValue, "max_output_bytes"},
		{"output too large", `"max_output_bytes": 16777217`, testAdapters, CodeInvalidValue, "max_output_bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(specJSON, `"adapter": "codex",`, `"adapter": "codex", `+tt.field+`,`, 1)
			cat, _, err := ParseSnapshot([]byte(data), tt.adapters)
			if tt.code == "" {
				p := cat.Profiles["senior-dev"]
				if err != nil || (p.MaxTurns != 40 && p.MaxOutputBytes != 1048576) {
					t.Fatalf("profile = %+v, %v", p, err)
				}
				return
			}
			if problems, ok := err.(Errors); ok {
				for _, problem := range problems {
					if problem.Path == "profiles.senior-dev."+tt.key && problem.Code == tt.code {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s at profiles.senior-dev.%s", err, tt.code, tt.key)
		})
	}
}

func TestContinuationProfileLimits(t *testing.T) {
	supported := continuationAdapters()
	for _, tc := range []struct {
		name, field string
		adapters    Adapters
		want        string
	}{
		{"negative", `"max_continues": -1`, supported, CodeInvalidValue},
		{"above maximum", `"max_continues": 5`, supported, CodeInvalidValue},
		{"unsupported", `"max_continues": 1`, testAdapters, CodeUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := strings.Replace(specJSON, `"adapter": "codex",`, `"adapter": "codex", `+tc.field+`,`, 1)
			_, _, err := ParseSnapshot([]byte(data), tc.adapters)
			problems, ok := err.(Errors)
			if ok {
				for _, p := range problems {
					if p.Path == "profiles.senior-dev.max_continues" && p.Code == tc.want {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s", err, tc.want)
		})
	}
}

func continuationAdapters() Adapters {
	adapters := append(Adapters{}, testAdapters...)
	for i := range adapters {
		if adapters[i].Name == adapterCodex {
			adapters[i].StepContinuation = true
		}
	}
	return adapters
}

const continuationStatus = `{"name":"status","type":"string","required":true,"max_bytes":10,"enum":["done","incomplete"]}`

func continuationManifest(limit string, fields string) string {
	data := specJSON
	if limit != "" {
		data = strings.Replace(data, `"adapter": "codex",`, `"adapter": "codex", "max_continues": `+limit+",", 1)
	}
	if fields != "" {
		data = strings.Replace(data, `"profile": "senior-dev"`, `"profile": "senior-dev", "output":{"fields":[`+fields+`]}`, 1)
	}
	return data
}

func TestContinuationSnapshotAndAuthority(t *testing.T) {
	var baseline, authority string
	for _, tc := range []struct {
		limit string
		want  int
	}{{"", 0}, {"0", 0}, {"1", 1}, {"4", 4}} {
		cat, snapshot, err := ParseSnapshot([]byte(continuationManifest(tc.limit, continuationStatus)), continuationAdapters())
		if err != nil || cat.Profiles["senior-dev"].MaxContinues != tc.want {
			t.Fatalf("limit %q: profile = %+v, err = %v", tc.limit, cat.Profiles["senior-dev"], err)
		}
		hash, ok := workflows.Authority(cat, "backend", "fix")
		if !ok {
			t.Fatal("missing workflow authority")
		}
		switch tc.limit {
		case "":
			baseline, authority = string(snapshot), hash
			if strings.Contains(baseline, "max_continues") {
				t.Fatalf("default limit present in %s", snapshot)
			}
		case "0":
			if string(snapshot) != baseline || hash != authority {
				t.Fatal("explicit zero changed snapshot or authority")
			}
		default:
			if !strings.Contains(string(snapshot), "max_continues") || hash == authority {
				t.Fatalf("limit %s missing from snapshot or authority", tc.limit)
			}
			authority = hash
		}
	}
}

func TestContinuationStepValidation(t *testing.T) {
	for _, tc := range []struct {
		name, limit, fields, workflowFresh, stepFresh, want string
	}{
		{name: "valid", limit: "1", fields: continuationStatus},
		{name: "reversed enum", limit: "1", fields: strings.Replace(continuationStatus, `"done","incomplete"`, `"incomplete","done"`, 1)},
		{name: "disabled", limit: "0", workflowFresh: "true"},
		{name: "missing output", limit: "1", want: "output.fields"},
		{name: "missing status", limit: "1", fields: `{"name":"summary","type":"string","max_bytes":20}`, want: "output.fields"},
		{name: "wrong type", limit: "1", fields: strings.Replace(continuationStatus, "string", "boolean", 1), want: "output.fields"},
		{name: "optional status", limit: "1", fields: strings.Replace(continuationStatus, "true", "false", 1), want: "output.fields"},
		{name: "wrong size", limit: "1", fields: strings.Replace(continuationStatus, "10", "11", 1), want: "output.fields"},
		{name: "missing enum member", limit: "1", fields: strings.Replace(continuationStatus, `,"incomplete"`, "", 1), want: "output.fields"},
		{name: "extra enum member", limit: "1", fields: strings.Replace(continuationStatus, `"incomplete"`, `"incomplete","extra"`, 1), want: "output.fields"},
		{name: "workflow fresh", limit: "1", fields: continuationStatus, workflowFresh: "true", want: "fresh_session"},
		{name: "workflow fresh with step false", limit: "1", fields: continuationStatus, workflowFresh: "true", stepFresh: "false", want: "fresh_session"},
		{name: "step fresh", limit: "1", fields: continuationStatus, workflowFresh: "false", stepFresh: "true", want: "fresh_session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := continuationManifest(tc.limit, tc.fields)
			if tc.workflowFresh != "" {
				data = strings.Replace(data, `"fix": {`, `"fix": {"fresh_session":`+tc.workflowFresh+",", 1)
			}
			if tc.stepFresh != "" {
				data = strings.Replace(data, `"profile": "senior-dev"`, `"profile": "senior-dev","fresh_session":`+tc.stepFresh, 1)
			}
			_, _, err := ParseSnapshot([]byte(data), continuationAdapters())
			if tc.want == "" && err == nil {
				return
			}
			if problems, ok := err.(Errors); ok && tc.want != "" {
				for _, p := range problems {
					if p.Code == CodeInvalidValue && p.Path == "workflows.fix.steps[0]."+tc.want {
						return
					}
				}
			}
			t.Fatalf("error = %v, want invalid field %q", err, tc.want)
		})
	}
}

func TestContinuationPromptFromManifest(t *testing.T) {
	const summary = `{"name":"summary","type":"string","required":true,"max_bytes":100}`
	for _, limit := range []string{"0", "1"} {
		cat, _, err := ParseSnapshot([]byte(continuationManifest(limit, continuationStatus+","+summary)), continuationAdapters())
		if err != nil {
			t.Fatal(err)
		}
		step := cat.Workflows["fix"].Steps[0]
		prompt := workflows.Prompt("Implement the requested change.", step, nil, nil, "")
		if got := strings.Contains(prompt, `{"status":"incomplete"}`); got != (limit == "1") {
			t.Fatalf("limit %s: prompt = %s", limit, prompt)
		}
	}
}
