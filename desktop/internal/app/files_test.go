package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client/guide"
)

func TestGuide(t *testing.T) {
	t.Parallel()
	copied := ""
	native := Native{
		CopyText: func(text string) bool { copied = text; return true },
		Install:  func() guide.Install { return guide.Install{Program: "/opt/goworker"} },
	}
	for _, tt := range []struct {
		name, method, path string
		native             Native
		wantStatus         int
		want               string
	}{
		{"read", http.MethodGet, "/guide", native, http.StatusOK, "`/opt/goworker`"},
		{"nothing known of the computer", http.MethodGet, "/guide", Native{}, http.StatusOK, "## What it is"},
		{"copy", http.MethodPost, "/guide/copy", native, http.StatusOK, `"copied":true`},
		{"no clipboard", http.MethodPost, "/guide/copy", Native{}, http.StatusInternalServerError, "CLIPBOARD_UNAVAILABLE"},
	} {
		w := httptest.NewRecorder()
		NewAssetHandler(http.NotFoundHandler(), nil, tt.native).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, http.NoBody))
		if w.Code != tt.wantStatus || !strings.Contains(w.Body.String(), tt.want) {
			t.Errorf("%s: %d %s, want %d with %q", tt.name, w.Code, w.Body, tt.wantStatus, tt.want)
		}
	}
	if want := guide.Text(native.Install()); copied != want {
		t.Errorf("copied %q, want the guide", copied)
	}
}

func TestSaveFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tests := []struct {
		name, path string
		native     bool
		wantStatus int
		wantSaved  bool
	}{
		{name: "chosen", path: filepath.Join(dir, "tool.go"), native: true, wantStatus: http.StatusOK, wantSaved: true},
		{name: "cancelled", native: true, wantStatus: http.StatusOK},
		{name: "a browser has no dialog", wantStatus: http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var native Native
			suggested := ""
			if tt.native {
				native.ChooseFile = func(name string) (string, error) {
					suggested = name
					return tt.path, nil
				}
			}
			w := httptest.NewRecorder()
			body := strings.NewReader(`{"name":"../../tool.go","text":"package tool"}`)
			NewAssetHandler(http.NotFoundHandler(), nil, native).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/files/save", body))
			if w.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d: %s", w.Code, tt.wantStatus, w.Body)
			}
			if tt.native && suggested != "tool.go" {
				t.Errorf("suggested name = %q, want only the file", suggested)
			}
			if tt.wantSaved {
				got, err := os.ReadFile(tt.path)
				if err != nil || string(got) != "package tool" {
					t.Errorf("saved %q, %v", got, err)
				}
			}
		})
	}
}
