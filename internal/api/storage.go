package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/retention"
)

func (s *server) handleStorageStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.hub.StorageStats(r.Context())
	respond(w, wireStorageStats(stats), err)
}

func (s *server) handleStoragePrune(w http.ResponseWriter, r *http.Request) {
	var req client.PruneRequest
	if !decode(w, r, &req, client.MaxPruneRequestBytes) {
		return
	}
	var olderThan time.Duration
	if req.OlderThan != "" {
		d, err := time.ParseDuration(req.OlderThan)
		if err != nil {
			problem(w, http.StatusBadRequest, "INVALID_REQUEST", fmt.Errorf("invalid older_than duration: %w", err))
			return
		}
		olderThan = d
	}
	result, err := s.hub.Prune(r.Context(), retention.Options{
		OlderThan: olderThan,
		MaxBytes:  req.MaxBytes,
		DryRun:    req.DryRun,
	})
	respond(w, wirePruneResult(result), err)
}

func wireStorageStats(stats retention.Stats) client.StorageStats {
	return client.StorageStats{
		TotalBytes:     stats.TotalBytes,
		FileCount:      stats.FileCount,
		EligibleBytes:  stats.EligibleBytes,
		ProtectedBytes: stats.ProtectedBytes,
	}
}

func wirePruneResult(result retention.Result) client.PruneResult {
	out := client.PruneResult{
		DryRun:         result.DryRun,
		Pruned:         make([]client.PrunedFile, 0, len(result.Pruned)),
		PrunedBytes:    result.PrunedBytes,
		PrunedCount:    result.PrunedCount,
		EventsDeleted:  result.EventsDeleted,
		RemainingBytes: result.RemainingBytes,
	}
	for _, f := range result.Pruned {
		out.Pruned = append(out.Pruned, client.PrunedFile{
			TaskID: f.TaskID,
			Path:   f.Path,
			Size:   f.Size,
			SHA256: f.SHA256,
			Reason: f.Reason,
		})
	}
	return out
}
