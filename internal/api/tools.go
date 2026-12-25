package api

import (
	"net/http"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

func (s *server) handleToolTry(w http.ResponseWriter, r *http.Request) {
	var req client.TryToolRequest
	if !decode(w, r, &req, client.MaxTryToolBytes) {
		return
	}
	trial, err := s.hub.TryTool(r.Context(), req.Tool, req.Secrets)
	respond(w, client.ToolTrial{Command: trial.Command, Tools: wireList(trial.Tools, func(info tools.Info) client.ToolInfo {
		return client.ToolInfo{Name: info.Name, Description: info.Description, ReadOnly: info.ReadOnly}
	})}, err)
}

func (s *server) handleSecrets(w http.ResponseWriter, _ *http.Request) {
	names, err := s.hub.SecretNames()
	respond(w, client.SecretList{Names: names}, err)
}

func (s *server) handleSetSecret(w http.ResponseWriter, r *http.Request) {
	var req client.SecretRequest
	if !decode(w, r, &req, client.MaxSecretBytes) {
		return
	}
	err := s.hub.SetSecret(r.Context(), r.PathValue("name"), req.Value)
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}
