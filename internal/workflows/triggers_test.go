package workflows

import (
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/git"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/schedule"
)

func TestTriggerSourceKey(t *testing.T) {
	cron, err := schedule.Parse("0 9 * * *", "UTC", schedule.Skip)
	if err != nil {
		t.Fatal(err)
	}
	issues, err := github.NewIssues("octo/widgets", "ready")
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := mail.New(mail.Config{Address: "Me@gmail.com", From: []string{"ana@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		trigger Trigger
		want    string
	}{
		{Trigger{Source: triggers.ScheduleSource, Schedule: cron, Cron: "0 9 * * *", Timezone: "UTC"}, "schedule/UTC/0 9 * * *"},
		{Trigger{Source: triggers.GitSource, Git: git.New("repo", "main")}, "git/repo/main"},
		{Trigger{Source: triggers.GitHubSource, GitHub: issues}, "github/octo/widgets/ready"},
		{Trigger{Source: triggers.MailSource, Mail: mailbox}, "mail/me@gmail.com imap.gmail.com:993/INBOX"},
		{Trigger{Source: triggers.FireSource}, "fire"},
	} {
		if got := tt.trigger.SourceKey(); got != tt.want {
			t.Errorf("source key of %s = %q, want %q", tt.trigger.Source, got, tt.want)
		}
	}
}
