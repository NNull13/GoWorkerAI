package hub

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPublishReturnsSortedAuthorityChanges(t *testing.T) {
	dir := t.TempDir()
	h := New(Deps{Store: openTestStore(t), Workspace: &stubWorkspace{}, StateDir: dir, Specs: testAdapters(), NewAgent: fakeFactory})
	first, err := h.Publish(t.Context(), []byte(runConfig), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	widened := strings.Replace(runConfig, `"profiles":{"agent":{"adapter":"fake"}}`, `"profiles":{"agent":{"adapter":"fake","access":"edit_and_run"}}`, 1)
	_, err = h.Publish(t.Context(), []byte(widened), first.ID, false)
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != AuthorityConfirmation {
		t.Fatalf("want authority confirmation, got %v", err)
	}
	if len(failure.Changes) == 0 || !slices.IsSorted(failure.Changes) || !slices.Contains(failure.Changes, "profile/agent") {
		t.Fatalf("changes %q", failure.Changes)
	}
	if !strings.Contains(failure.Error(), "--yes") {
		t.Fatalf("CLI message changed: %v", failure)
	}
}
