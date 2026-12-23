package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestParseDiffSplitsFilesAndKeepsRawPatch(t *testing.T) {
	patches := []string{
		"diff --git a/dir b/file.txt b/dir b/file.txt\nold mode 100644\nnew mode 100755\n",
		"diff --git a/old.txt b/old.txt\n--- a/old.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-removed\n",
		"diff --git a/before.txt b/after.txt\nsimilarity index 100%\nrename from before.txt\nrename to after.txt\n",
		"diff --git \"a/caf\\303\\251.txt\" \"b/caf\\303\\251.txt\"\n--- /dev/null\n+++ \"b/caf\\303\\251.txt\"\n@@ -0,0 +1 @@\n+<script>bad</script>\n",
		"diff --git a/bin.dat b/bin.dat\nGIT binary patch\nliteral 5\nMcmZQzWctql00IpG0{{R3\n",
	}
	names := []string{"dir b/file.txt", "old.txt", "after.txt", "café.txt", "bin.dat"}
	files := parseDiff(strings.Join(patches, ""))
	if len(files) != len(names) {
		t.Fatalf("files = %+v", files)
	}
	for i, f := range files {
		if f.Path != names[i] || f.Patch != patches[i] {
			t.Errorf("file %d = %+v", i, f)
		}
	}
	if files := parseDiff(""); len(files) != 0 {
		t.Fatalf("empty diff = %+v", files)
	}
}

func TestReadArtifactRejectsOutsidePathsAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	artifacts := filepath.Join(dir, "artifacts", "t1")
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(artifacts, "verify.log")
	if err := os.Symlink(outside, log); err != nil {
		t.Fatal(err)
	}
	rel := "artifacts/t1/verify.log"
	for _, path := range []string{outside, log, "../artifacts/t1/verify.log", "artifacts/t1/../t1/verify.log", rel} {
		if _, _, err := readArtifact(dir, "t1", "verify", ".log", path, 20, true); err == nil {
			t.Fatalf("read disallowed path %s", path)
		}
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("discarded\nfailed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readArtifact(dir, "t1", "verify", ".log", log, 6, true); err == nil {
		t.Fatalf("read absolute path %s", log)
	}
	output, truncated, err := readArtifact(dir, "t1", "verify", ".log", rel, 6, true)
	if err != nil || output != "failed" || !truncated {
		t.Fatalf("tail = %q, truncated %v, %v", output, truncated, err)
	}
	output, truncated, err = readArtifact(dir, "t1", "verify", ".log", rel, 64, true)
	if err != nil || output != "discarded\nfailed" || truncated {
		t.Fatalf("whole log = %q, truncated %v, %v", output, truncated, err)
	}
}

func TestFailedStepReadsBothReasonFormats(t *testing.T) {
	for _, reason := range []string{
		"step test failed with exit status 1; see artifacts/t_1/test.log",
		"check_failed: step test failed with exit status 1; see artifacts/t_1/test.log\nFAIL e2e\n",
	} {
		step, log, ok := failedStep(reason)
		if !ok || step != "test" || log != "artifacts/t_1/test.log" {
			t.Errorf("failedStep(%q) = %q, %q, %v", reason, step, log, ok)
		}
	}
	if _, _, ok := failedStep("cancelled by operator"); ok {
		t.Error("an unrelated reason parsed as a step failure")
	}
}

func TestPassedChecksCountsImplicitAndExplicitChecks(t *testing.T) {
	t.Parallel()
	var explicit workflowForm
	if err := json.Unmarshal([]byte(`{"steps":[{"id":"build","type":"agent"},{"id":"test","type":"check"},{"id":"gate","type":"approval"}]}`), &explicit); err != nil {
		t.Fatal(err)
	}
	event := func(kind string, step int, data string) client.Event {
		return client.Event{Kind: kind, Step: step, Data: json.RawMessage(data)}
	}
	tests := []struct {
		name     string
		events   []client.Event
		workflow workflowForm
		want     []checkResult
	}{
		{
			name:   "check inside its agent step",
			events: []client.Event{event("check_passed", 1, `{"step":"implement.check"}`)},
			want:   []checkResult{{Step: "implement.check", Status: checkPassed}},
		},
		{
			name:     "separate check step completion",
			workflow: explicit,
			events:   []client.Event{event("step_completed", 1, `{"step":"test","output":"ok"}`)},
			want:     []checkResult{{Step: "test", Status: checkPassed, Output: "ok"}},
		},
		{
			name:   "one entry per check",
			events: []client.Event{event("check_passed", 1, `{"step":"a.check"}`), event("check_passed", 1, `{"step":"a.check"}`)},
			want:   []checkResult{{Step: "a.check", Status: checkPassed}},
		},
		{
			name:   "checks after the approval step and failures are left out",
			events: []client.Event{event("check_passed", 4, `{"step":"later.check"}`), event("check_failed", 1, `{"step":"a.check"}`)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := passedChecks(tt.events, tt.workflow, 3)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("passedChecks() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
