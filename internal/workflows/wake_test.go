package workflows

import "testing"

func TestWakeNext(t *testing.T) {
	for handoff, want := range map[string]string{`{"next":"wait","notes":"x"}`: WakeNextWait, `{"next":"done"}`: WakeNextDone} {
		if got, err := WakeNext(handoff); err != nil || got != want {
			t.Errorf("WakeNext(%s) = %q, %v, want %q", handoff, got, err, want)
		}
	}
	for _, handoff := range []string{`{}`, `{"next":"later"}`, `{"next":1}`, `not json`} {
		if _, err := WakeNext(handoff); err == nil {
			t.Errorf("WakeNext(%s) accepted an invalid handoff", handoff)
		}
	}
	if !(Wake{On: DefaultWakeOn}).Wakes(MailboxChildFailed) || (Wake{On: DefaultWakeOn}).Wakes(MailboxApprovalRequested) {
		t.Error("default wake kinds")
	}
}

func TestAuthorityIgnoresWakeKindOrder(t *testing.T) {
	catalog := func(on ...string) Catalog {
		return Catalog{
			Projects: map[string]Project{"repo": {}},
			Workflows: map[string]Workflow{"coordinate": {Projects: []string{"repo"}, Steps: []Step{
				{ID: "coordinate", Kind: StepAgent, Wake: &Wake{On: on, MaxWakes: 3}},
			}}},
		}
	}
	first, ok := Authority(catalog(MailboxChildFinished, MailboxChildFailed), "repo", "coordinate")
	second, _ := Authority(catalog(MailboxChildFailed, MailboxChildFinished), "repo", "coordinate")
	narrower, _ := Authority(catalog(MailboxChildFailed), "repo", "coordinate")
	if !ok || first != second || first == narrower {
		t.Fatalf("authority = %s, %s, %s", first, second, narrower)
	}
}
