package cli

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestTeamWorkCommand(t *testing.T) {
	c, seen := startRecordingDaemon(t, map[string]canned{"GET /team/work": {body: `{"days":7,"work":[]}`}})
	if out := run(t, c, "team", "work", "--days", "7"); !strings.Contains(out, `"days":7`) || seen()[0].URI != "/team/work?days=7" {
		t.Errorf("team work = %s after %+v", out, seen())
	}
	refused(t, c, 2, "goworker team work [--days N]", "team", "work", "--days", "x")
}

func TestViewTeamWork(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		work client.TeamWork
		want string
	}{
		{"nothing", client.TeamWork{Days: 30}, "No task ended in the last 30 days.\n"},
		{
			"one step", client.TeamWork{Days: 30, Work: []client.MemberWork{{Member: "ana", TaskID: "t_1", Workflow: "fix", StepID: "do", Outcome: "done", Rounds: 3, SentBack: client.WorkSentBack{Review: 1, Person: 1}}}},
			"MEMBER  TASK  WORKFLOW  STEP  OUTCOME  ROUNDS  SENT-BACK\nana     t_1   fix       do    done     3       2\n",
		},
	}
	for _, tt := range tests {
		if got := (output{}).view(tt.work); got != tt.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tt.name, got, tt.want)
		}
	}
}
