package guide

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(page, firstSection)
	usual := filepath.Join(base, "goworker")
	for _, tt := range []struct {
		name    string
		install Install
		want    []string
		without []string
	}{
		{name: "nothing known", without: []string{"## On this computer"}},
		{name: "the usual directory", install: Install{StateDir: usual}, without: []string{"## On this computer"}},
		{
			name:    "a program outside the PATH",
			install: Install{Program: "/opt/Go Worker/goworker", StateDir: usual},
			want:    []string{"## On this computer\n\nGoWorkerAI is installed", "`'/opt/Go Worker/goworker'`"},
			without: []string{"is not the usual one"},
		},
		{
			name:    "another state directory",
			install: Install{Program: "/usr/bin/goworker", StateDir: "/srv/it's"},
			want:    []string{"`/usr/bin/goworker`", `goworker --state-dir '/srv/it'\''s' status`},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Text(tt.install)
			if !strings.HasPrefix(got, "# ") || strings.Count(got, firstSection) != 1 || !strings.HasSuffix(got, firstSection+rest) {
				t.Fatalf("the page is not whole:\n%s", got)
			}
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("no %q in:\n%s", want, got[:800])
				}
			}
			for _, without := range tt.without {
				if strings.Contains(got, without) {
					t.Errorf("unexpected %q", without)
				}
			}
		})
	}
}
