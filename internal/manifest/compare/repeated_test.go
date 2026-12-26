package compare

import (
	"slices"
	"testing"
)

func TestRepeated(t *testing.T) {
	const same = " are the same: check that both are meant"
	for _, tt := range []struct {
		name, config string
		want         []string
	}{
		{"nothing", `{"projects":{"shop":{"check":{"argv":["go","test","-run","A","-run","B"]}}}}`, nil},
		{"members", `{"team":{"ana":{"profile":"dev","role":"builder","description":"x"},"bo":{"profile":"dev","role":"builder","description":"x","max_parallel":2},"cy":{"profile":"dev","role":"builder","description":"y"}}}`,
			[]string{"members ana and bo" + same}},
		{"tools", `{"tools":[{"name":"a","kind":"script","argv":["/bin/x"]},{"name":"b","kind":"script","argv":["/bin/x"]},{"name":"task.note","kind":"hub"},{"name":"task.status","kind":"hub"}]}`,
			[]string{"tools a and b" + same}},
		{"steps", `{"workflows":{"fix":{"steps":[{"id":"a","type":"agent","prompt":"x"},{"id":"c","type":"check"},{"id":"b","type":"agent","prompt":"x"},{"id":"d","type":"check"}]}}}`,
			[]string{"workflows.fix.steps: steps a and b" + same}},
		{"steps of different branches", `{"workflows":{"fix":{"steps":[{"id":"s","type":"parallel","branches":[{"name":"x","steps":[{"id":"a","type":"agent"}]},{"name":"y","steps":[{"id":"b","type":"agent"}]}]}]}}}`, nil},
		{"steps of one branch", `{"workflows":{"fix":{"steps":[{"id":"s","type":"parallel","branches":[{"name":"x","steps":[{"id":"a","type":"agent"},{"id":"b","type":"agent"}]}]}]}}}`,
			[]string{"workflows.fix.steps[s].branches[x].steps: steps a and b" + same}},
		{"command pasted twice", `{"projects":{"shop":{"check":{"argv":["go","test","./...","go","test","./..."]}}}}`,
			[]string{"projects.shop.check.argv repeats part of itself from entry 4 on: check that it is meant"}},
		{"entry again", `{"profiles":{"dev":{"tools":["a","b","a"]}}}`,
			[]string{"profiles.dev.tools has the same entry at 1 and 3: check that it is meant"}},
		{"schemas are left alone", `{"tools":[{"name":"a","input_schema":{"enum":["x","x"]}}]}`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Repeated([]byte(tt.config))
			if err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("warnings = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}
