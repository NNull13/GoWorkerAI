package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
