package api

import (
	"errors"
	"net/http"
	"net/url"
)

func providerRefresh(w http.ResponseWriter, r *http.Request) (refresh, valid bool) {
	q, parseErr := url.ParseQuery(r.URL.RawQuery)
	if parseErr != nil || len(q) > 1 || (len(q) == 1 && (len(q["refresh"]) != 1 || q.Get("refresh") != "1")) {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", errors.New("invalid query"))
		return false, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return q.Get("refresh") == "1", true
}

func (s *server) handleProviders(w http.ResponseWriter, r *http.Request) {
	refresh, valid := providerRefresh(w, r)
	if !valid {
		return
	}
	report, err := s.hub.Providers(r.Context(), refresh)
	if err != nil {
		problem(w, http.StatusInternalServerError, "INTERNAL", errors.New("provider report unavailable"))
		return
	}
	respond(w, report, nil)
}

func (s *server) handleLimits(w http.ResponseWriter, r *http.Request) {
	refresh, valid := providerRefresh(w, r)
	if !valid {
		return
	}
	report, err := s.hub.Limits(r.Context(), refresh)
	if err != nil {
		problem(w, http.StatusInternalServerError, "INTERNAL", errors.New("provider limits unavailable"))
		return
	}
	respond(w, report, nil)
}
