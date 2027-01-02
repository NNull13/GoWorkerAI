package edit

import (
	"strings"
	"testing"
)

func TestAddProject(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	delete(at(d, "projects", "app").(Document), "check")
	if err := AddProject(d, "web", NewProject{Root: "/web", Setup: []string{"npm", "ci"}, Check: []string{"npm", "test"}}, changesOf(t, "check=npm run test:unit", "setup=")); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, at(d, "projects", "web")); got != `{"check":{"argv":["npm","run","test:unit"],"timeout":"10m"},"max_parallel":1,"root":"/web"}` {
		t.Errorf("project = %s", got)
	}
	if got := asJSON(t, at(d, "workflows", "fix", "projects")); got != `["app","web"]` {
		t.Errorf("the workflow works on %s", got)
	}
	if got := asJSON(t, tool(d, "task.submit")["projects"]); got != `["app","web"]` {
		t.Errorf("tasks can be launched in %s", got)
	}
	// Only the steps that change files run the tests.
	steps := asJSON(t, at(d, "workflows", "fix", "steps"))
	if !strings.Contains(steps, `{"check":true,"id":"do","max_fix_attempts":2`) || strings.Count(steps, `"check"`) != 1 {
		t.Errorf("steps = %s", steps)
	}
	if err := AddProject(d, "web", NewProject{}, nil); err == nil {
		t.Error("added the same project twice")
	}
}

func TestSetProjectFollowsItsTests(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	checks := func(want int) {
		t.Helper()
		if got := strings.Count(asJSON(t, at(d, "workflows")), `"check":true`); got != want {
			t.Errorf("%d steps run the tests, want %d", got, want)
		}
	}
	for _, step := range []struct {
		change string
		want   int
	}{{"check=", 0}, {"check=make test", 1}, {"check.timeout=20m", 1}, {"check=", 0}} {
		if err := SetProject(d, "app", changesOf(t, step.change)); err != nil {
			t.Fatal(err)
		}
		checks(step.want)
	}
	if err := ReplaceProject(d, "app", Document{"root": "/app", "check": Document{"argv": []any{"x"}}}); err != nil {
		t.Fatal(err)
	}
	checks(1)
}

func TestRemoveProject(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	if err := RemoveProject(d, "app"); err == nil || !strings.Contains(err.Error(), "needed by the workflow fix, the trigger night") {
		t.Errorf("removing a project in use = %v", err)
	}
	if err := AddProject(d, "web", NewProject{Root: "/web"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := RemoveProject(d, "web"); err != nil {
		t.Fatal(err)
	}
	if want := readSample(t); !Same(d, want) {
		t.Errorf("adding and removing a project left\n%s\nwant\n%s", asJSON(t, d), asJSON(t, want))
	}
	if err := RemoveProject(d, "web"); err == nil {
		t.Error("removed a project that is not there")
	}
}
