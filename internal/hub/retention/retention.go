// Package retention removes the old files and events of finished tasks.
package retention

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
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// ReasonOlderThan indicates removal because a file exceeded OlderThan.
	ReasonOlderThan = "older_than"
	// ReasonMaxBytes indicates removal to bring remaining bytes under MaxBytes.
	ReasonMaxBytes = "max_bytes"
)

const (
	// firstDelay is how long after start the first automatic prune runs.
	firstDelay = time.Minute
	// interval is the time between automatic prunes.
	interval = 24 * time.Hour
	// checkInterval is how often the retention loop looks at the clock.
	checkInterval = time.Minute
)

// Options controls Prune. Zero limits are not applied.
// KeepPartialWork protects the partial work a failed task saved, which can be
// the only copy of that work once its workspace is gone.
type Options struct {
	OlderThan       time.Duration
	MaxBytes        int64
	DryRun          bool
	KeepPartialWork bool
}

// Stats summarizes per-attempt artifact usage under the state directory.
type Stats struct {
	TotalBytes     int64
	FileCount      int
	EligibleBytes  int64
	ProtectedBytes int64
}

// Validate reports a limit that has no meaning.
func (o Options) Validate() error {
	if o.OlderThan < 0 {
		return errors.New("older_than must not be negative")
	}
	if o.MaxBytes < 0 {
		return errors.New("max_bytes must not be negative")
	}
	return nil
}

// PrunedFile describes one artifact file removed (or selected during a dry run).
type PrunedFile struct {
	TaskID string
	Path   string
	Size   int64
	SHA256 string
	Reason string
}

// Result reports what Prune removed (or would remove in dry-run mode).
type Result struct {
	DryRun         bool
	Pruned         []PrunedFile
	PrunedBytes    int64
	PrunedCount    int
	EventsDeleted  int64
	RemainingBytes int64
}

// Store is what a prune needs from the store of the hub.
type Store interface {
	TaskStatuses(ctx context.Context) (map[string]tasks.Status, error)
	RecordTaskEvent(ctx context.Context, taskID string, event tasks.Event) error
	PruneEvents(ctx context.Context, opts storage.EventPruneOptions) (int64, error)
}

// Pruner removes what the finished tasks left. One prune runs at a time.
type Pruner struct {
	Files statedir.Dir
	Store Store
	Now   func() time.Time
	// Limits returns the retention of the active configuration.
	Limits func(ctx context.Context) (workflows.Retention, error)
	// Caches are trimmed by the automatic prune, when set.
	Caches *BuildCaches

	mu   sync.Mutex
	next time.Time // of the automatic prune, guarded by mu
}

type artifactFile struct {
	taskID   string
	absPath  string
	relPath  string
	size     int64
	modTime  time.Time
	eligible bool
}

type prunedData struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Reason string `json:"reason"`
}

// prunable returns true only for succeeded, failed, and cancelled tasks.
// Interrupted tasks and all non-terminal tasks (including paused) are protected.
func prunable(status tasks.Status) bool {
	switch status {
	case tasks.Succeeded, tasks.Failed, tasks.Cancelled, tasks.TaskRejected:
		return true
	default:
		return false
	}
}

// Stats scans per-attempt artifact files under the state directory and classifies
// their bytes as eligible (terminal succeeded/failed/cancelled tasks) or protected.
func (p *Pruner) Stats(ctx context.Context) (Stats, error) {
	files, err := p.scanArtifacts(ctx)
	if err != nil {
		return Stats{}, err
	}
	var stats Stats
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
// bytes do not exceed opts.MaxBytes. Zero limits are not applied, and opts must
// be valid.
// Every deleted file records an artifact_pruned audit event on its task with
// the file's SHA-256 digest computed before deletion.
func (p *Pruner) Prune(ctx context.Context, opts Options) (Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.prune(ctx, opts)
}

// Run prunes automatically until ctx ends; see auto.
func (p *Pruner) Run(ctx context.Context) {
	tick := time.NewTicker(checkInterval)
	defer tick.Stop()
	for {
		p.auto(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// auto prunes with the limits of the active retention once firstDelay
// after its first call and then every interval by the clock. It skips
// the pass while another prune runs and tries again at the next call. It
// keeps the protections of Prune, and the partial work of failed tasks.
func (p *Pruner) auto(ctx context.Context) {
	if !p.mu.TryLock() {
		return
	}
	defer p.mu.Unlock()
	now := p.Now()
	if p.next.IsZero() {
		p.next = now.Add(firstDelay)
	}
	// A next run further away than interval means the clock went back.
	if now.Before(p.next) && p.next.Sub(now) <= interval {
		return
	}
	limits, err := p.Limits(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return
	}
	p.next = now.Add(interval)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("automatic prune: %v", err)
		}
		return
	}
	if p.Caches != nil {
		p.Caches.Trim(ctx)
	}
	if limits.MaxAge == 0 && limits.MaxBytes == 0 {
		return
	}
	result, err := p.prune(ctx, Options{OlderThan: limits.MaxAge, MaxBytes: limits.MaxBytes, KeepPartialWork: true})
	switch {
	case err != nil:
		if ctx.Err() == nil {
			log.Printf("automatic prune: %v", err)
		}
	case result.PrunedCount > 0 || result.EventsDeleted > 0:
		log.Printf("automatic prune removed %d files (%d bytes) and %d events", result.PrunedCount, result.PrunedBytes, result.EventsDeleted)
	}
}

func (p *Pruner) prune(ctx context.Context, opts Options) (Result, error) {
	files, err := p.scanArtifacts(ctx)
	if err != nil {
		return Result{}, err
	}
	selected, remaining := pick(files, opts, p.Now())
	result := Result{DryRun: opts.DryRun, Pruned: []PrunedFile{}}
	for _, item := range selected {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		pruned, err := p.pruneFile(ctx, item, opts.DryRun)
		if err != nil {
			return result, err
		}
		result.Pruned = append(result.Pruned, pruned)
		result.PrunedBytes += pruned.Size
		result.PrunedCount++
	}
	eventsDeleted, err := p.Store.PruneEvents(ctx, storage.EventPruneOptions{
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

// selection is a file that a rule removes, with the rule.
type selection struct {
	artifactFile
	reason string
}

// pick chooses the eligible files that are too old, and then the oldest ones
// until all files fit the byte budget. remaining is what the kept files take.
func pick(files []artifactFile, opts Options, now time.Time) (selected []selection, remaining int64) {
	var eligible []artifactFile
	for _, f := range files {
		remaining += f.size
		if f.eligible && (!opts.KeepPartialWork || filepath.Base(f.relPath) != statedir.PartialWork) {
			eligible = append(eligible, f)
		}
	}
	slices.SortFunc(eligible, func(a, b artifactFile) int {
		return cmp.Or(a.modTime.Compare(b.modTime), cmp.Compare(a.relPath, b.relPath))
	})
	for _, f := range eligible {
		// The files go from the oldest to the newest, so age always comes first.
		switch {
		case opts.OlderThan > 0 && now.Sub(f.modTime) > opts.OlderThan:
			selected = append(selected, selection{f, ReasonOlderThan})
		case opts.MaxBytes > 0 && remaining > opts.MaxBytes:
			selected = append(selected, selection{f, ReasonMaxBytes})
		default:
			return selected, remaining
		}
		remaining -= f.size
	}
	return selected, remaining
}

// pruneFile hashes a file and, unless it is a dry run, removes it.
func (p *Pruner) pruneFile(ctx context.Context, item selection, dryRun bool) (PrunedFile, error) {
	if resolved, err := p.Files.Absolute(item.relPath); err == nil {
		item.absPath = resolved
	} else if item.absPath == "" {
		return PrunedFile{}, fmt.Errorf("resolve artifact %s: %w", item.relPath, err)
	}
	digest, err := fileSHA256(item.absPath)
	if err != nil {
		return PrunedFile{}, fmt.Errorf("hash artifact %s: %w", item.relPath, err)
	}
	if !dryRun {
		if err := p.removeArtifact(ctx, item.artifactFile, digest, item.reason); err != nil {
			return PrunedFile{}, err
		}
	}
	return PrunedFile{TaskID: item.taskID, Path: item.relPath, Size: item.size, SHA256: digest, Reason: item.reason}, nil
}

func (p *Pruner) removeArtifact(ctx context.Context, file artifactFile, digest, reason string) error {
	payload, err := json.Marshal(prunedData{Path: file.relPath, Size: file.size, SHA256: digest, Reason: reason})
	if err != nil {
		return err
	}
	if err := os.Remove(file.absPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove artifact %s: %w", file.relPath, err)
	}
	if err := p.Store.RecordTaskEvent(ctx, file.taskID, tasks.Event{Kind: tasks.ArtifactPruned, Data: payload}); err != nil {
		return fmt.Errorf("record artifact_pruned for %s: %w", file.relPath, err)
	}
	return nil
}

func (p *Pruner) scanArtifacts(ctx context.Context) ([]artifactFile, error) {
	entries, err := os.ReadDir(p.Files.Artifacts)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	statuses, err := p.Store.TaskStatuses(ctx)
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
		eligible := known && prunable(status)
		taskDir := p.Files.TaskArtifacts(taskID)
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
			rel, err := p.Files.Relative(path)
			if err != nil {
				rel, err = filepath.Rel(p.Files.Artifacts, path)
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
