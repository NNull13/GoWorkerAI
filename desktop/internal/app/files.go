package app

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/client/guide"
)

// handleFiles registers the route that saves a text where the person chooses, and nowhere else.
func handleFiles(mux *http.ServeMux, chooseFile func(name string) (string, error)) {
	mux.HandleFunc("POST /files/save", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
			Text string `json:"text"`
		}
		if !decodeJSON(w, r, &req, client.MaxPublishConfigBytes) {
			return
		}
		path, err := "", errors.New("no file dialog")
		if chooseFile != nil {
			path, err = chooseFile(filepath.Base(req.Name))
		}
		if err != nil {
			err = &apiError{status: http.StatusInternalServerError, Code: "DIALOG_UNAVAILABLE", Message: err.Error()}
		} else if path != "" {
			err = os.WriteFile(path, []byte(req.Text), 0o600)
		}
		writeResult(w, map[string]string{"path": path}, err)
	})
}

// handleGuide registers the routes that read and copy the page that a person gives to their agent.
func handleGuide(mux *http.ServeMux, native Native) {
	text := func() string {
		if native.Install == nil {
			return guide.Text(guide.Install{})
		}
		return guide.Text(native.Install())
	}
	mux.HandleFunc("GET /guide", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"text": text()})
	})
	mux.HandleFunc("POST /guide/copy", func(w http.ResponseWriter, _ *http.Request) {
		var err error
		if native.CopyText == nil || !native.CopyText(text()) {
			err = &apiError{status: http.StatusInternalServerError, Code: "CLIPBOARD_UNAVAILABLE", Message: "could not copy the guide"}
		}
		writeResult(w, map[string]bool{"copied": err == nil}, err)
	})
}
