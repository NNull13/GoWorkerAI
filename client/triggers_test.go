package client

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestTriggerRequests(t *testing.T) {
	var method, path, body string
	c := &Client{http: &http.Client{Transport: deadlineTransport(func(r *http.Request) (*http.Response, error) {
		method, path = r.Method, r.URL.Path
		body = ""
		if r.Body != nil {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			body = string(data)
		}
		response := `{"accepted":true}`
		switch r.URL.Path {
		case "/triggers":
			response = `{"triggers":[{"id":"intake","source":"fire","events":[]}]}`
		case "/triggers/intake/fire":
			response = `{"source":"trigger/intake","deduplicated":true}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(response))}, nil
	})}}
	ctx := t.Context()
	list, err := c.ListTriggers(ctx)
	if err != nil || method != http.MethodGet || path != "/triggers" || len(list.Triggers) != 1 || list.Triggers[0].ID != "intake" {
		t.Fatalf("ListTriggers = %+v, %v, request %s %s", list, err, method, path)
	}
	req := FireTriggerRequest{RequestID: "one", Data: []byte(`{"title":"hello"}`)}
	task, err := c.FireTrigger(ctx, "intake", req)
	if err != nil || method != http.MethodPost || path != "/triggers/intake/fire" ||
		body != `{"request_id":"one","data":{"title":"hello"}}` || !task.Deduplicated || task.Source != "trigger/intake" {
		t.Fatalf("FireTrigger = %+v, %v, request %s %s %s", task, err, method, path, body)
	}
	if result, err := c.PauseTrigger(ctx, "intake"); err != nil || !result.Accepted || path != "/triggers/intake/pause" {
		t.Fatalf("PauseTrigger = %+v, %v, request %s", result, err, path)
	}
	if result, err := c.ResumeTrigger(ctx, "intake"); err != nil || !result.Accepted || path != "/triggers/intake/resume" {
		t.Fatalf("ResumeTrigger = %+v, %v, request %s", result, err, path)
	}
}
