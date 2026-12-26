package api

import (
	"errors"
	"net/http"
)

func (s *server) handleTaskDiff(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	snapshot := query["snapshot"]
	if len(query) > 1 || len(query) == 1 && (len(snapshot) != 1 || snapshot[0] == "") {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", errors.New("the only query parameter is snapshot, once and not empty"))
		return
	}
	diff, err := s.hub.TaskDiff(r.Context(), r.PathValue("id"), query.Get("snapshot"))
	respond(w, diff, err)
}
