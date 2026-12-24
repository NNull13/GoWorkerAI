package hub

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const (
	// PruneReasonOlderThan indicates removal because a file exceeded OlderThan.
	PruneReasonOlderThan = "older_than"
	// PruneReasonMaxBytes indicates removal to bring remaining bytes under MaxBytes.
	PruneReasonMaxBytes = "max_bytes"
)

const (
	// pruneDelay is how long after start the first automatic prune runs.
	pruneDelay = time.Minute
	// pruneEvery is the time between automatic prunes.
	pruneEvery = 24 * time.Hour
	// pruneCheckEvery is how often the retention loop looks at the clock.
	pruneCheckEvery = time.Minute
)

// PruneOptions controls Hub.Prune. Zero limits are not applied.
// KeepPartialWork protects the partial work a failed task saved, which can be
// the only copy of that work once its workspace is gone.
type PruneOptions struct {
	OlderThan       time.Duration
	MaxBytes        int64
	DryRun          bool
	KeepPartialWork bool
}

// StorageStats summarizes per-attempt artifact usage under the state directory.
type StorageStats struct {
	TotalBytes     int64
	FileCount      int
	EligibleBytes  int64
	ProtectedBytes int64
}

// PrunedFile describes one artifact file removed (or selected during a dry run).
type PrunedFile struct {
	TaskID string
	Path   string
	Size   int64
	SHA256 string
	Reason string
}

// PruneResult reports what Hub.Prune removed (or would remove in dry-run mode).
type PruneResult struct {
	DryRun         bool
	Pruned         []PrunedFile
	PrunedBytes    int64
	PrunedCount    int
	EventsDeleted  int64
	RemainingBytes int64
}

type artifactFile struct {
	taskID   string
	absPath  string
	relPath  string
	size     int64
	modTime  time.Time
	eligible bool
}

type artifactPrunedData struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Reason string `json:"reason"`
}

// isPrunableStatus returns true only for succeeded, failed, and cancelled tasks.
// Interrupted tasks and all non-terminal tasks (including paused) are protected.
func isPrunableStatus(status tasks.Status) bool {
	switch status {
	case tasks.Succeeded, tasks.Failed, tasks.Cancelled, tasks.TaskRejected:
		return true
	default:
		return false
	}
}

// StorageStats scans per-attempt artifact files under ArtifactsDir and classifies
// their bytes as eligible (terminal succeeded/failed/cancelled tasks) or protected.
func (h *Hub) StorageStats(ctx context.Context) (StorageStats, error) {
	files, err := h.scanArtifacts(ctx)
	if err != nil {
		return StorageStats{}, err
	}
	var stats StorageStats
	for _, f := range files {
		stats.TotalBytes += f.size
		stats.FileCount++
		if f.eligible {
			stats.EligibleBytes += f.size
		} else {
			stats.ProtectedBytes += f.size
		}
	}
	return stats, nil
}

// Prune removes eligible per-attempt artifact files older than opts.OlderThan
// first, then removes the oldest remaining eligible files until total artifact
// bytes do not exceed opts.MaxBytes. Zero limits are not applied.
// Every deleted file records an artifact_pruned audit event on its task with
// the file's SHA-256 digest computed before deletion.
func (h *Hub) Prune(ctx context.Context, opts PruneOptions) (PruneResult, error) {
	h.pruneMu.Lock()
	defer h.pruneMu.Unlock()
	return h.prune(ctx, opts)
}

// runRetention prunes automatically until ctx ends; see autoPrune.
func (h *Hub) runRetention(ctx context.Context) {
	tick := time.NewTicker(pruneCheckEvery)
	defer tick.Stop()
	for {
		h.autoPrune(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// autoPrune prunes with the limits of the active retention once pruneDelay
// after its first call and then every pruneEvery by the hub's clock. It skips
// the pass while another prune runs and tries again at the next call. It
// keeps the protections of Prune, and the partial work of failed tasks.
func (h *Hub) autoPrune(ctx context.Context) {
	if !h.pruneMu.TryLock() {
		return
	}
	defer h.pruneMu.Unlock()
	now := h.now()
	if h.pruneNext.IsZero() {
		h.pruneNext = now.Add(pruneDelay)
	}
	// A next run further away than pruneEvery means the clock went back.
	if now.Before(h.pruneNext) && h.pruneNext.Sub(now) <= pruneEvery {
		return
	}
	cat, err := h.activeCatalog(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return
	}
	h.pruneNext = now.Add(pruneEvery)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("automatic prune: %v", err)
		}
		return
	}
	limits := cat.Retention
	if limits.MaxAge == 0 && limits.MaxBytes == 0 {
		return
	}
	result, err := h.prune(ctx, PruneOptions{OlderThan: limits.MaxAge, MaxBytes: limits.MaxBytes, KeepPartialWork: true})
	switch {
	case err != nil:
		if ctx.Err() == nil {
			log.Printf("automatic prune: %v", err)
		}
	case result.PrunedCount > 0 || result.EventsDeleted > 0:
		log.Printf("automatic prune removed %d files (%d bytes) and %d events", result.PrunedCount, result.PrunedBytes, result.EventsDeleted)
	}
}

func (h *Hub) prune(ctx context.Context, opts PruneOptions) (PruneResult, error) {
	if opts.OlderThan < 0 {
		return PruneResult{}, &Error{Kind: InputInvalid, Err: errors.New("older_than must not be negative")}
	}
	if opts.MaxBytes < 0 {
		return PruneResult{}, &Error{Kind: InputInvalid, Err: errors.New("max_bytes must not be negative")}
	}
	files, err := h.scanArtifacts(ctx)
	if err != nil {
		return PruneResult{}, err
	}
	var remaining int64
	var eligible []artifactFile
	for _, f := range files {
		remaining += f.size
		if f.eligible && (!opts.KeepPartialWork || filepath.Base(f.relPath) != partialWorkFile) {
			eligible = append(eligible, f)
		}
	}
	slices.SortFunc(eligible, func(a, b artifactFile) int {
		return cmp.Or(a.modTime.Compare(b.modTime), cmp.Compare(a.relPath, b.relPath))
	})

	result := PruneResult{DryRun: opts.DryRun, Pruned: []PrunedFile{}}
	now := h.now()
	var selected []struct {
		file   artifactFile
		reason string
	}
	var kept []artifactFile

	for _, f := range eligible {
		if opts.OlderThan > 0 && now.Sub(f.modTime) > opts.OlderThan {
			selected = append(selected, struct {
				file   artifactFile
				reason string
			}{file: f, reason: PruneReasonOlderThan})
			remaining -= f.size
		} else {
			kept = append(kept, f)
		}
	}
	if opts.MaxBytes > 0 && remaining > opts.MaxBytes {
		for _, f := range kept {
			if remaining <= opts.MaxBytes {
				break
			}
			selected = append(selected, struct {
				file   artifactFile
				reason string
			}{file: f, reason: PruneReasonMaxBytes})
			remaining -= f.size
		}
	}

	for _, item := range selected {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		absPath := item.file.absPath
		if resolved, err := h.absState(item.file.relPath); err == nil {
			absPath = resolved
		} else if absPath == "" {
			return result, fmt.Errorf("resolve artifact %s: %w", item.file.relPath, err)
		}
		digest, err := fileSHA256(absPath)
		if err != nil {
			return result, fmt.Errorf("hash artifact %s: %w", item.file.relPath, err)
		}
		if !opts.DryRun {
			item.file.absPath = absPath
			if err := h.removeArtifact(ctx, item.file, digest, item.reason); err != nil {
				return result, err
			}
		}
		result.Pruned = append(result.Pruned, PrunedFile{
			TaskID: item.file.taskID,
			Path:   item.file.relPath,
			Size:   item.file.size,
			SHA256: digest,
			Reason: item.reason,
		})
		result.PrunedBytes += item.file.size
		result.PrunedCount++
	}
	eventsDeleted, err := h.db.PruneEvents(ctx, storage.EventPruneOptions{
		OlderThan: opts.OlderThan,
		MaxBytes:  opts.MaxBytes,
		DryRun:    opts.DryRun,
	})
	if err != nil {
		return result, fmt.Errorf("prune ephemeral events: %w", err)
	}
	result.EventsDeleted = eventsDeleted
	result.RemainingBytes = remaining
	return result, nil
}

func (h *Hub) removeArtifact(ctx context.Context, file artifactFile, digest, reason string) error {
	payload, err := json.Marshal(artifactPrunedData{Path: file.relPath, Size: file.size, SHA256: digest, Reason: reason})
	if err != nil {
		return err
	}
	if err := os.Remove(file.absPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove artifact %s: %w", file.relPath, err)
	}
	if err := h.db.RecordTaskEvent(ctx, file.taskID, tasks.Event{Kind: tasks.ArtifactPruned, Data: payload}); err != nil {
		return fmt.Errorf("record artifact_pruned for %s: %w", file.relPath, err)
	}
	return nil
}

func (h *Hub) scanArtifacts(ctx context.Context) ([]artifactFile, error) {
	entries, err := os.ReadDir(h.artifactsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	statuses, err := h.db.TaskStatuses(ctx)
	if err != nil {
		return nil, err
	}

	var files []artifactFile
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		taskID := entry.Name()
		status, known := statuses[taskID]
		eligible := known && isPrunableStatus(status)
		taskDir := filepath.Join(h.artifactsDir, taskID)
		err := filepath.WalkDir(taskDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() != taskID && strings.HasPrefix(d.Name(), ".git-index-") {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
				return nil
			}
			// Skip the workspace base commit pointer recorded at taskDir/base.
			if filepath.Dir(path) == taskDir && d.Name() == "base" {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			rel, err := h.relState(path)
			if err != nil {
				rel, err = filepath.Rel(h.artifactsDir, path)
				if err != nil {
					return err
				}
				rel = filepath.ToSlash(rel)
			}
			files = append(files, artifactFile{
				taskID:   taskID,
				absPath:  path,
				relPath:  rel,
				size:     info.Size(),
				modTime:  info.ModTime(),
				eligible: eligible,
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
