package api

import (
	"errors"
	"net/http"
	"net/url"
)

func (s *server) handleProviders(w http.ResponseWriter, r *http.Request) {
	q, parseErr := url.ParseQuery(r.URL.RawQuery)
	if parseErr != nil || len(q) > 1 || (len(q) == 1 && (len(q["refresh"]) != 1 || q.Get("refresh") != "1")) {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", errors.New("invalid query"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	report, err := s.hub.Providers(r.Context(), q.Get("refresh") == "1")
	if err != nil {
		problem(w, http.StatusInternalServerError, "INTERNAL", errors.New("provider report unavailable"))
		return
	}
	respond(w, report, nil)
}
