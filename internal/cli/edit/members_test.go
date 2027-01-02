package edit

import (
	"strings"
	"testing"
)

func TestAddMember(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, like  string
		args        []string
		wantMember  string
		wantProfile string
		wantErr     string
	}{
		{
			name: "can only read unless it says more", args: []string{"role=Tester", "provider=codex"},
			wantMember:  `{"description":"Tester","profile":"new","role":"Tester"}`,
			wantProfile: `{"access":"read_only","adapter":"codex"}`,
		},
		{
			name: "antigravity searches the web", args: []string{"role=Tester", "provider=codex", "partners=antigravity"},
			wantMember:  `{"description":"Tester","profile":"new","role":"Tester"}`,
			wantProfile: `{"access":"read_only","adapter":"codex","alternates":[{"adapter":"antigravity"}],"network":true}`,
		},
		{
			name: "copy", like: "ana", args: []string{"description=Also writes", "tools-=notes"},
			wantMember:  `{"description":"Also writes","profile":"new","role":"Writer"}`,
			wantProfile: `{"access":"edit","adapter":"codex","tools":["task.submit"]}`,
		},
		{name: "no role", args: []string{"provider=codex"}, wantErr: "role=ROLE"},
		{name: "copy of nobody", like: "eva", wantErr: "there is no member eva; there is: ana, rev"},
		{name: "unknown field", args: []string{"rol=x"}, wantErr: `a member has no field "rol"; it has: role, description, max_parallel, access`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := readSample(t)
			err := AddMember(d, "new", tt.like, changesOf(t, tt.args...))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := asJSON(t, at(d, "team", "new")); got != tt.wantMember {
				t.Errorf("member = %s, want %s", got, tt.wantMember)
			}
			if got := asJSON(t, at(d, "profiles", "new")); got != tt.wantProfile {
				t.Errorf("profile = %s, want %s", got, tt.wantProfile)
			}
			if got := asJSON(t, at(d, "profiles", "ana", "tools")); got != `["notes","task.submit"]` {
				t.Errorf("the tools of ana = %s, want them as they were", got)
			}
		})
	}
	if err := AddMember(readSample(t), "ana", "", nil); err == nil || !strings.Contains(err.Error(), "already a member ana") {
		t.Errorf("adding ana again = %v", err)
	}
}

func TestDefineMemberTakesWhatMemberShows(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	shown, err := Member(d, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if err := DefineMember(d, "eva", shown, changesOf(t, "role=Editor")); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, at(d, "team", "eva")); got != `{"description":"Writes","profile":"eva","role":"Editor"}` {
		t.Errorf("member = %s", got)
	}
	if got := asJSON(t, at(d, "profiles", "eva", "adapter")); got != `"codex"` {
		t.Errorf("adapter = %s", got)
	}
	if err := ReplaceMember(d, "eva", Document{"role": "Tester", "adapter": "claude"}); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, at(d, "team", "eva")) + asJSON(t, at(d, "profiles", "eva")); got != `{"profile":"eva","role":"Tester"}{"adapter":"claude"}` {
		t.Errorf("replaced member = %s", got)
	}
}

// Providers that take turns work at the same time, so the team makes room for them.
func TestSetMemberMakesRoomForProvidersThatTakeTurns(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	if err := SetMember(d, "ana", changesOf(t, "partners=claude,antigravity", "share=rotate")); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, []any{at(d, "max_slots"), at(d, "projects", "app", "max_parallel"), at(d, "team", "ana", "max_parallel")}); got != `[3,3,3]` {
		t.Errorf("slots, project and member = %s, want 3 of each", got)
	}
	if err := SetMember(d, "ana", changesOf(t, "partners=", "share=")); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, []any{at(d, "max_slots"), at(d, "team", "ana", "max_parallel")}); got != `[3,1]` {
		t.Errorf("slots and member = %s, want the member back at 1", got)
	}
	if err := SetMember(d, "rev", changesOf(t, "partners=codex", "share=rotate", "max_parallel=1")); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, at(d, "team", "rev", "max_parallel")); got != `1` {
		t.Errorf("max_parallel = %s, want the one that was asked for", got)
	}
}

func TestRemoveMember(t *testing.T) {
	t.Parallel()
	d := readSample(t)
	if err := RemoveMember(d, "ana"); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, Names(d, "profiles")); got != `["rev"]` {
		t.Errorf("profiles = %s, want the one of ana gone", got)
	}
	// A step names the profile of rev.
	if err := RemoveMember(d, "rev"); err == nil || !strings.Contains(err.Error(), ".profile=PROFILE") || at(d, "team", "rev") == nil {
		t.Errorf("removing a member that a step names = %v, team %v", err, d["team"])
	}
	// Somebody else has the same profile, so the step goes on with them.
	at(d, "team").(Document)["leo"] = Document{"profile": "rev", "role": "Reviewer"}
	if err := RemoveMember(d, "rev"); err != nil || at(d, "profiles", "rev") == nil {
		t.Errorf("removing one of two with a profile = %v, profiles %v", err, d["profiles"])
	}
	if err := RemoveMember(d, "ana"); err == nil || !strings.Contains(err.Error(), "no member ana") {
		t.Errorf("removing again = %v", err)
	}
}
