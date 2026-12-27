package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func (s *server) handleTaskLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	query := r.URL.Query()
	if !query.Has("step") {
		if len(query) > 0 {
			problem(w, http.StatusBadRequest, "INVALID_REQUEST", errors.New("round, repair and tail need step"))
			return
		}
		logs, err := s.hub.TaskLogs(r.Context(), id)
		respond(w, client.TaskLogList{Logs: append([]client.TaskLog{}, logs...)}, err)
		return
	}
	opts, err := logOptions(query)
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	text, err := s.hub.TaskLog(r.Context(), id, opts)
	respond(w, text, err)
}

// logOptions reads the query of a request for one log. Unknown and repeated
// parameters are refused. The step is only matched against the task's logs,
// never used as a path.
func logOptions(query url.Values) (client.TaskLogOptions, error) {
	var opts client.TaskLogOptions
	for key, values := range query {
		if len(values) != 1 {
			return opts, fmt.Errorf("query parameter %q must appear once", key)
		}
		if key == "step" {
			opts.Step = values[0]
			continue
		}
		n, err := strconv.Atoi(values[0])
		switch {
		case key != "round" && key != "repair" && key != "tail":
			return opts, fmt.Errorf("unknown query parameter %q", key)
		case err != nil || n < 0 || n == 0 && key != "repair":
			return opts, fmt.Errorf("%s must be a number: from 1, or from 0 for repair", key)
		case key == "round":
			opts.Round = n
		case key == "repair":
			opts.Repair = &n
		default:
			opts.Tail = n
		}
	}
	if opts.Step == "" {
		return opts, errors.New("step must not be empty")
	}
	return opts, nil
}
