package main

import "testing"

func TestFailedStepReadsBothReasonFormats(t *testing.T) {
	for _, reason := range []string{
		"step test failed with exit status 1; see /s/artifacts/t_1/test.log",
		"check_failed: step test failed with exit status 1; see /s/artifacts/t_1/test.log\nFAIL e2e\n",
	} {
		step, log, ok := failedStep(reason)
		if !ok || step != "test" || log != "/s/artifacts/t_1/test.log" {
			t.Errorf("failedStep(%q) = %q, %q, %v", reason, step, log, ok)
		}
	}
	if _, _, ok := failedStep("cancelled by operator"); ok {
		t.Error("an unrelated reason parsed as a step failure")
	}
}
