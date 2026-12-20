package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/storage"
)

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	after, opts, err := eventQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	events, err := s.hub.Events(r.Context(), after, opts.Limit, opts.Wait, opts.Task)
	if err != nil {
		respond(w, nil, err)
		return
	}
	page, err := feedPage(after, events)
	respond(w, page, err)
}

type eventPage struct {
	Events []json.RawMessage `json:"events"`
	Next   int64             `json:"next"`
}

func feedPage(after int64, events []storage.FeedEvent) (eventPage, error) {
	page := eventPage{Events: make([]json.RawMessage, 0, len(events)), Next: after}
	remaining := client.MaxResponseBytes - 64 // Reserve space for the list and cursor.
	for _, event := range events {
		value, err := json.Marshal(wireEvent(event.Event, event.TaskID))
		if err != nil {
			return eventPage{}, err
		}
		remaining -= len(value) + 1
		if remaining < 0 {
			if len(page.Events) == 0 {
				return eventPage{}, client.ErrResponseTooLarge
			}
			break
		}
		page.Events = append(page.Events, value)
		page.Next = event.Seq
	}
	return page, nil
}

func eventQuery(rawQuery string) (after int64, opts client.EventsOptions, err error) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return 0, opts, err
	}
	for key, values := range query {
		switch key {
		case "after", "limit", "wait", "task":
			if len(values) != 1 {
				return 0, opts, fmt.Errorf("duplicate query parameter %q", key)
			}
		default:
			return 0, opts, fmt.Errorf("unknown query parameter %q", key)
		}
	}
	if query.Has("after") {
		after, err = strconv.ParseInt(query.Get("after"), 10, 64)
		if err != nil || after < 0 {
			return 0, opts, errors.New("after must be a nonnegative sequence number")
		}
	}
	opts.Limit = 200
	if query.Has("limit") {
		limit, err := strconv.ParseInt(query.Get("limit"), 10, 64)
		if err != nil || limit <= 0 {
			return 0, opts, errors.New("limit must be a positive integer")
		}
		opts.Limit = int(min(limit, 1000))
	}
	if query.Has("wait") {
		wait, err := time.ParseDuration(query.Get("wait"))
		if err != nil || wait < 0 {
			return 0, opts, errors.New("wait must be a nonnegative duration")
		}
		opts.Wait = min(wait, client.MaxEventWait)
	}
	opts.Task = query.Get("task")
	return after, opts, nil
}

func (s *server) handleHub(w http.ResponseWriter, r *http.Request) {
	status, err := s.hub.Status(r.Context())
	respond(w, client.HubStatus(status), err)
}
