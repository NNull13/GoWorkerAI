package reading_test

import (
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// The review sends the work back once, and the person approves the second round.
func TestTeamWorkCountsTheRoundsOfEachMember(t *testing.T) {
	config := strings.NewReplacer(
		`"prompt":"Implement."`, `"role":"Implementer","prompt":"Implement."`,
		`"prompt":"Review."`, `"role":"Reviewer","prompt":"Review."`,
		`"type":"agent","profile":"dev",`, `"type":"agent",`,
		`"type":"agent","profile":"reviewer",`, `"type":"agent",`,
		`"workflows":`, `"team":{"dev":{"profile":"dev","role":"Implementer","description":"Builds."},"rev":{"profile":"reviewer","role":"Reviewer","description":"Reviews."},
			"lead":{"profile":"lead","role":"Lead","description":"Queues."}},"workflows":`,
		`"profiles":{`, `"tools":[{"name":"task.submit","kind":"hub","workflows":["demo"]}],"profiles":{"lead":{"adapter":"fake","access":"read_only","tools":["task.submit"]},`,
	).Replace(hubtest.ReworkConfig(2))
	c := hubtest.StartContinueHub(t, config, hubtest.Sequence(
		hubtest.Implemented(), hubtest.Verdict("changes", "Add a test."), hubtest.Implemented(), hubtest.Verdict("approve", "")))
	task := c.SubmitTask(t, "repo")
	if work, err := c.TeamWork(t.Context(), 0); err != nil || work.Days != 30 || work.Work == nil || len(work.Work) != 0 {
		t.Fatalf("work of an open task = %+v, %v", work, err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	gate := hubtest.SoleApproval(t, c.Db)
	byPerson := tasks.WithActor(t.Context(), tasks.Actor{Kind: tasks.ActorOperator})
	if _, err := c.Decide(byPerson, gate.ID, gate.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Succeeded)
	work, err := c.TeamWork(t.Context(), 500)
	if err != nil || work.Days != 90 || len(work.Work) != 2 {
		t.Fatalf("work = %+v, %v", work, err)
	}
	dev, rev := work.Work[0], work.Work[1]
	if dev.Member != "dev" || dev.Role != "Implementer" || dev.Outcome != client.WorkAccepted || dev.Rounds != 2 || dev.SentBack.Review != 1 || !dev.Checked {
		t.Errorf("implementer = %+v", dev)
	}
	if rev.Kind != client.WorkReviewed || rev.Rounds != 2 || rev.ReviewsSentBack != 1 || rev.PersonDecided != 1 || rev.PersonDisagreed != 0 {
		t.Errorf("reviewer = %+v", rev)
	}
	c.Clock.Advance(31 * 24 * time.Hour)
	if work, err := c.TeamWork(t.Context(), 0); err != nil || len(work.Work) != 0 {
		t.Errorf("work after a month = %+v, %v", work, err)
	}
}
