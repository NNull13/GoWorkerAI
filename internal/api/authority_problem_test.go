package api

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/hub"
)

func TestAuthorityProblemChanges(t *testing.T) {
	for _, tc := range []struct {
		code string
		want bool
	}{{"AUTHORITY_CONFIRMATION", true}, {"OTHER", false}} {
		w := httptest.NewRecorder()
		problem(w, 409, tc.code, &hub.Error{Kind: hub.AuthorityConfirmation, Err: errors.New("changed"), Changes: []string{"profile/a", "workflow/b"}})
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		got, ok := body["changes"]
		if ok != tc.want || (ok && !reflect.DeepEqual(got, []any{"profile/a", "workflow/b"})) {
			t.Fatalf("%s: %v", tc.code, body)
		}
	}
}
