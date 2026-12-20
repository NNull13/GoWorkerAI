package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestRequestChangesValidationAndHappyPath(t *testing.T) {
	rec := &recorder{}
	mux := stubMux(rec)
	dir := stubDaemon(t, mux)
	api := client.New(client.SocketPath(dir))
	t.Cleanup(api.CloseIdleConnections)
	b := newClientBackend(api, dir, "")

	for name, tc := range map[string]struct {
		hash     string
		feedback string
		wantCode string
	}{
		"empty feedback":      {hash: "fullhash", feedback: "   \n\t ", wantCode: "FEEDBACK_REQUIRED"},
		"too long feedback":   {hash: "fullhash", feedback: strings.Repeat("x", maxFeedbackLength+1), wantCode: "FEEDBACK_REQUIRED"},
		"missing subjecthash": {hash: "", feedback: "please fix", wantCode: "INVALID_REQUEST"},
	} {
		err := b.RequestChanges(t.Context(), "a_1", tc.hash, tc.feedback)
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != tc.wantCode || apiErr.status != http.StatusBadRequest {
			t.Errorf("%s: got %#v, want code %s", name, err, tc.wantCode)
		}
	}
	if rec.has("POST /approvals/a_1") {
		t.Fatal("invalid request_changes reached the daemon")
	}

	if err := b.RequestChanges(t.Context(), "a_1", "fullhash", "  fix the error handling  "); err != nil {
		t.Fatalf("happy path error: %v", err)
	}
	var got client.DecisionRequest
	if err := json.Unmarshal([]byte(rec.body["POST /approvals/a_1"]), &got); err != nil {
		t.Fatal(err)
	}
	if got.Decision != client.DecisionRequestChanges || got.Hash != "fullhash" || got.Feedback != "fix the error handling" {
		t.Fatalf("decision body = %+v", got)
	}

	h := newTestHandler(t, b)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/approvals/a_1/request-changes", strings.NewReader(`{"hash":"fullhash","feedback":"update test"}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"accepted":true`) {
		t.Fatalf("route response = %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/approvals/a_1/request-changes", strings.NewReader(`{"hash":"fullhash","feedback":"   "}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "FEEDBACK_REQUIRED") {
		t.Fatalf("route empty feedback = %d %s", w.Code, w.Body)
	}
}

func TestRecoveryRecoverAndResumeForce(t *testing.T) {
	rec := &recorder{}
	mux := http.NewServeMux()
	hasChanges := true
	mux.HandleFunc("GET /tasks/{id}/recovery", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		if r.PathValue("id") == "t_missing" {
			reply(w, http.StatusNotFound, client.ErrorResponse{Code: "NOT_FOUND", Message: "task not found"})
			return
		}
		reply(w, http.StatusOK, client.Recovery{
			Workspace:    "/tmp/ws",
			HasChanges:   &hasChanges,
			ProcessGroup: "dead",
			Actions:      []string{"discard", "keep", "retry"},
		})
	})
	mux.HandleFunc("POST /tasks/{id}/recovery/{action}", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, "")
		if r.PathValue("id") == "t_conflict" {
			reply(w, http.StatusConflict, client.ErrorResponse{Code: "CONFLICT", Message: "not interrupted"})
			return
		}
		action := r.PathValue("action")
		res := client.RecoveryResult{Accepted: true}
		switch action {
		case "keep":
			res.Branch = "goworker/t_1"
			res.Commit = "abc123"
		case "retry":
			res.TaskID = "t_retry"
		}
		reply(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) {
		rec.add(r, r.URL.RawQuery)
		reply(w, http.StatusOK, client.ResumeResult{Resumed: true})
	})

	dir := stubDaemon(t, mux)
	api := client.New(client.SocketPath(dir))
	t.Cleanup(api.CloseIdleConnections)
	b := newClientBackend(api, dir, "")

	info, err := b.Recovery(t.Context(), "t_1")
	if err != nil {
		t.Fatal(err)
	}
	if info.HasChanges == nil || !*info.HasChanges || len(info.Actions) != 3 {
		t.Fatalf("recovery = %+v", info)
	}

	if _, err := b.Recovery(t.Context(), "t_missing"); err == nil {
		t.Fatal("expected NOT_FOUND for missing task")
	} else {
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != "NOT_FOUND" || apiErr.status != http.StatusNotFound {
			t.Fatalf("missing recovery error = %#v", err)
		}
	}

	for _, action := range []string{"discard", "keep", "retry"} {
		res, err := b.Recover(t.Context(), "t_1", action)
		if err != nil || !res.Accepted {
			t.Fatalf("recover %s = %+v, %v", action, res, err)
		}
		if action == "keep" && res.Branch != "goworker/t_1" {
			t.Fatalf("keep result = %+v", res)
		}
		if action == "retry" && res.TaskID != "t_retry" {
			t.Fatalf("retry result = %+v", res)
		}
	}

	if _, err := b.Recover(t.Context(), "t_1", "explode"); err == nil {
		t.Fatal("expected error for invalid recovery action")
	} else {
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != "INVALID_REQUEST" {
			t.Fatalf("invalid action error = %#v", err)
		}
	}

	if _, err := b.Recover(t.Context(), "t_conflict", "discard"); err == nil {
		t.Fatal("expected CONFLICT for non-interrupted task")
	} else {
		var apiErr *apiError
		if !errors.As(err, &apiErr) || apiErr.Code != "CONFLICT" || apiErr.status != http.StatusConflict {
			t.Fatalf("conflict error = %#v", err)
		}
	}

	if err := b.ResumeForce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rec.body["POST /resume"] != "force=true" {
		t.Fatalf("resume query = %q, want force=true", rec.body["POST /resume"])
	}

	h := newTestHandler(t, b)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/t_1/recovery", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"process_group":"dead"`) {
		t.Fatalf("GET recovery route = %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tasks/t_1/recovery/retry", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"task_id":"t_retry"`) {
		t.Fatalf("POST recovery route = %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/resume?force=true", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"resumed":true`) {
		t.Fatalf("POST resume force route = %d %s", w.Code, w.Body)
	}
}

func TestUsageMappingIncludingNulls(t *testing.T) {
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tokensIn := int64(1200)
	tokensOut := int64(300)
	cost := int64(5000)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /usage", func(w http.ResponseWriter, r *http.Request) {
		days := 7
		if r.URL.Query().Get("days") == "14" {
			days = 14
		}
		reply(w, http.StatusOK, client.UsageReport{
			Days: days,
			Attempts: []client.UsageAttempt{
				{
					TaskID:       "t_1",
					Attempt:      1,
					Profile:      "default",
					Provider:     "fake",
					StartedAt:    at,
					DurationMS:   450,
					TokensIn:     &tokensIn,
					TokensOut:    &tokensOut,
					CostMicroUSD: &cost,
				},
				{
					TaskID:     "t_2",
					Attempt:    1,
					Profile:    "default",
					Provider:   "fake",
					StartedAt:  at,
					DurationMS: 200,
				},
			},
			Totals: []client.UsageTotal{
				{
					Day:                 "2026-12-20",
					Profile:             "default",
					Provider:            "fake",
					Attempts:            2,
					UnknownAttempts:     1,
					UnknownCostAttempts: 1,
					TokensIn:            1200,
					TokensOut:           300,
					CostMicroUSD:        5000,
				},
			},
		})
	})

	dir := stubDaemon(t, mux)
	api := client.New(client.SocketPath(dir))
	t.Cleanup(api.CloseIdleConnections)
	b := newClientBackend(api, dir, "")

	report, err := b.Usage(t.Context(), 14)
	if err != nil {
		t.Fatal(err)
	}
	if report.Days != 14 || len(report.Attempts) != 2 {
		t.Fatalf("report = %+v", report)
	}
	if report.Attempts[0].TokensIn == nil || *report.Attempts[0].TokensIn != 1200 {
		t.Fatalf("known tokens = %+v", report.Attempts[0])
	}
	if report.Attempts[1].TokensIn != nil || report.Attempts[1].TokensOut != nil || report.Attempts[1].CostMicroUSD != nil {
		t.Fatalf("unknown tokens should stay nil: %+v", report.Attempts[1])
	}

	h := newTestHandler(t, b)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage?days=7", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /usage = %d %s", w.Code, w.Body)
	}
	var raw struct {
		Attempts []map[string]any `json:"attempts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Attempts[1]["tokens_in"] != nil || raw.Attempts[1]["tokens_out"] != nil || raw.Attempts[1]["cost_micro_usd"] != nil {
		t.Fatalf("expected null unknown fields in JSON: %+v", raw.Attempts[1])
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage?days=999", nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_REQUEST") {
		t.Fatalf("invalid days = %d %s", w.Code, w.Body)
	}
}
