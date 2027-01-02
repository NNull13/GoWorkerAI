package api

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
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

func (s *server) handleModels(w http.ResponseWriter, r *http.Request) {
	refresh, valid := providerRefresh(w, r)
	if !valid {
		return
	}
	report, err := s.hub.Models(r.Context(), r.PathValue("provider"), refresh)
	switch {
	case errors.Is(err, providers.ErrModelProvider):
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
	case err != nil:
		problem(w, http.StatusInternalServerError, "INTERNAL", errors.New("provider models unavailable"))
	default:
		respond(w, report, nil)
	}
}
