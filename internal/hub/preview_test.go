package hub_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const previewConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{"dev":{"adapter":"fake","access":"edit"},"rev":{"adapter":"fake"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev"},
		{"id":"gate","type":"approval","of":["implement"]},
		{"id":"review","type":"agent","profile":"rev"}
	]}},
	"rails":{"diff":{"max_lines":100}}
}`

// startPreviewHub runs a hub whose agents change something and end at once.
func startPreviewHub(t *testing.T) *hub.Hub {
	t.Helper()
	h := hub.New(hub.Deps{
		Store: hubtest.OpenStore(t), Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}, StateDir: t.TempDir(),
		Specs: hubtest.Adapters(), NewAgent: hubtest.FakeFactory,
	})
	hubtest.StartHub(t, h)
	return h
}

func placeOf(change hub.PreviewChange) string {
	return strings.Trim(change.Thing+" "+change.Name+" "+change.Field, " ")
}

func TestPreviewPutsPermissionsFirst(t *testing.T) {
	h := startPreviewHub(t)
	hubtest.PublishConfig(t, h, previewConfig)
	for _, tt := range []struct {
		name, old, new string
		permissions    []string
		others         []string
	}{
		{"nothing", "", "", nil, nil},
		{"profile", `"dev":{"adapter":"fake","access":"edit"}`, `"dev":{"adapter":"fake","access":"edit_and_run","instructions":"Work.","timeout":"1h"}`,
			[]string{"profile dev access"}, []string{"profile dev instructions", "profile dev timeout"}},
		{"prompt", `"id":"review",`, `"id":"review","prompt":"Look.",`, nil, []string{"step review prompt"}},
		{"prompt and another step", `{"id":"review",`, `{"id":"more","type":"agent","profile":"rev"},{"id":"review","prompt":"Look.",`, []string{"step more"}, []string{"step review prompt"}},
		{"looser rule", `"max_lines":100`, `"max_lines":200`, []string{"rule diff.max_lines"}, nil},
		{"stricter rule", `"max_lines":100`, `"max_lines":50`, nil, []string{"rule diff.max_lines"}},
		{"policy of an approval", `"id":"gate",`, `"id":"gate","policy":"never",`, []string{"step gate policy"}, nil},
		{"more tasks at once", `"rails"`, `"max_slots":4,"language":"es","rails"`, []string{"setting max_slots"}, []string{"setting language"}},
		{"more tasks of a project", `"root":"/repo"`, `"root":"/repo","max_parallel":2`, []string{"project repo max_parallel"}, nil},
		{"trigger", `"rails"`, `"triggers":{"daily":{"source":"schedule","project":"repo","cron":"0 9 * * *","target":{"workflow":"demo"}}},"rails"`, []string{"trigger daily"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next := []byte(strings.Replace(previewConfig, tt.old, tt.new, 1))
			before, err := h.ActiveCatalog(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			preview, err := h.Preview(t.Context(), next)
			if err != nil {
				t.Fatal(err)
			}
			var permissions, others []string
			for _, change := range preview.Changes {
				if !change.Permission {
					others = append(others, placeOf(change))
					continue
				}
				if len(others) > 0 {
					t.Errorf("%s comes after what is not a permission", placeOf(change))
				}
				permissions = append(permissions, placeOf(change))
			}
			if !slices.Equal(permissions, tt.permissions) || !slices.Equal(others, tt.others) {
				t.Errorf("permissions %q and others %q, want %q and %q", permissions, others, tt.permissions, tt.others)
			}
			// The preview announces what the publication then asks to confirm.
			_, err = h.Publish(t.Context(), next, preview.Active, false)
			var confirm *fault.Error
			if errors.As(err, &confirm) && confirm.Kind == fault.AuthorityConfirmation {
				if !slices.Equal(confirm.Changes, preview.Authority) {
					t.Errorf("authority = %q, but the publication asks for %q", preview.Authority, confirm.Changes)
				}
			} else if err != nil || len(preview.Authority) > 0 {
				t.Errorf("authority = %q, but the publication answered %v", preview.Authority, err)
			}
			if len(tt.permissions) == 0 != (len(preview.Authority) == 0) {
				t.Errorf("authority = %q with the permissions %q", preview.Authority, permissions)
			}
			if err == nil {
				active, activeErr := h.Intake.Store.Active(t.Context())
				if activeErr != nil {
					t.Fatal(activeErr)
				}
				if _, err := h.Publish(t.Context(), []byte(previewConfig), active.ID, true); err != nil {
					t.Fatal(err)
				}
			}
			if after, err := h.ActiveCatalog(t.Context()); err != nil || len(after.Workflows) != len(before.Workflows) {
				t.Errorf("the active configuration changed: %v", err)
			}
		})
	}
}

func TestPreviewOfTheFirstConfiguration(t *testing.T) {
	h := startPreviewHub(t)
	preview, err := h.Preview(t.Context(), []byte(previewConfig))
	if err != nil {
		t.Fatal(err)
	}
	if preview.Active != "none" || len(preview.Changes) != 5 || len(preview.Authority) != 0 || len(preview.Stops) != 0 {
		t.Errorf("preview = %+v", preview)
	}
	if _, err := h.Intake.Store.Active(t.Context()); err == nil {
		t.Error("the preview published the configuration")
	}
	var invalid *fault.Error
	if _, err := h.Preview(t.Context(), []byte(`{}`)); !errors.As(err, &invalid) || invalid.Kind != fault.ConfigInvalid {
		t.Errorf("preview of a wrong configuration = %v", err)
	}
}

func TestPreviewNamesTheTasksThatStop(t *testing.T) {
	h := startPreviewHub(t)
	hubtest.PublishConfig(t, h, previewConfig)
	task := hubtest.SubmitOn(t, h, "demo", "repo")
	hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.AwaitingApproval)
	for _, tt := range []struct {
		name, old, new string
		want           []string
	}{
		{"a step to come", `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","access":"edit"}`, []string{task.ID}},
		{"a step that ran", `"dev":{"adapter":"fake","access":"edit"}`, `"dev":{"adapter":"fake","access":"edit_and_run"}`, nil},
	} {
		preview, err := h.Preview(t.Context(), []byte(strings.Replace(previewConfig, tt.old, tt.new, 1)))
		if err != nil || !slices.Equal(preview.Stops, tt.want) {
			t.Errorf("%s: stops = %q, %v, want %q", tt.name, preview.Stops, err, tt.want)
		}
	}
	if got, err := h.Intake.Store.Get(t.Context(), task.ID); err != nil || got.Status != tasks.AwaitingApproval {
		t.Errorf("the preview touched the task: %+v, %v", got, err)
	}
}
