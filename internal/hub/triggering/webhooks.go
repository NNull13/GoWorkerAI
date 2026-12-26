package triggering

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// WebhookKeyPrefix starts every webhook key, as Standard Webhooks writes them.
	WebhookKeyPrefix = "whsec_"
	webhookKeyBytes  = 32
)

// Webhooks returns how other programs can reach the webhook triggers, and the
// IDs of those triggers. Nothing listens before the first publication.
func (h *Poller) Webhooks(ctx context.Context) (settings workflows.Webhooks, ids []string, err error) {
	cat, err := h.Catalogs.ActiveCatalog(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return workflows.Webhooks{}, nil, nil
	}
	if err != nil {
		return workflows.Webhooks{}, nil, err
	}
	for id, trigger := range cat.Triggers {
		if trigger.Source == triggers.WebhookSource {
			ids = append(ids, id)
		}
	}
	return cat.Webhooks, ids, nil
}

// CreateWebhookKey gives a webhook trigger a new key and returns it. The one
// that it had stops working at once. The key goes to a file that only the user
// of the daemon can read, and nothing else returns or logs it.
func (h *Poller) CreateWebhookKey(ctx context.Context, id string) (string, error) {
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	cat, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil {
		return "", err
	}
	trigger, ok := cat.Triggers[id]
	if !ok {
		return "", storage.ErrNotFound
	}
	if trigger.Source != triggers.WebhookSource {
		return "", &fault.Error{Kind: fault.InputInvalid, Err: errors.New("only webhook triggers have a key")}
	}
	raw := make([]byte, webhookKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make a webhook key: %w", err)
	}
	key := WebhookKeyPrefix + base64.StdEncoding.EncodeToString(raw)
	if err := os.MkdirAll(h.Files.WebhookKeys(), 0o700); err != nil {
		return "", err
	}
	// Recorded first: a key that works always has its event.
	data, err := json.Marshal(map[string]string{"trigger_id": id})
	if err != nil {
		return "", err
	}
	if err := h.Store.RecordHubEvent(ctx, tasks.WebhookKeyCreated, data); err != nil {
		return "", err
	}
	if err := statedir.WriteFile(h.webhookKeyPath(id), []byte(key)); err != nil {
		return "", fmt.Errorf("keep the webhook key: %w", err)
	}
	return key, nil
}

// WebhookKey returns the key of a webhook trigger, or an empty one when nobody
// made it yet.
func (h *Poller) WebhookKey(id string) (string, error) {
	key, err := os.ReadFile(h.webhookKeyPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(key), err
}

// ReceiveWebhook admits a request that has the key of a webhook trigger. It
// starts nothing when the request does not meet the conditions.
func (h *Poller) ReceiveWebhook(ctx context.Context, id string, item triggers.Item) (tasks.Task, bool, error) {
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	cat, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil {
		return tasks.Task{}, false, err
	}
	trigger, ok := cat.Triggers[id]
	if !ok || trigger.Source != triggers.WebhookSource || !cat.Webhooks.On() {
		return tasks.Task{}, false, storage.ErrNotFound
	}
	if !trigger.Conditions.Met(item.Fields) {
		return tasks.Task{}, false, h.Store.SaveTrigger(ctx, nil, itemEvent(id, item, tasks.TriggerSkipped, skipConditions))
	}
	return h.admitAnswered(ctx, id, trigger, item, "")
}

// webhookKeyPath does not depend on how the file system compares names.
func (h *Poller) webhookKeyPath(id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(h.Files.WebhookKeys(), hex.EncodeToString(sum[:16])+".key")
}

// PruneWebhookKeys deletes the keys of the triggers that are gone.
func (h *Poller) PruneWebhookKeys(cat workflows.Catalog) {
	if h.Files.Root == "" {
		return
	}
	paths, err := filepath.Glob(filepath.Join(h.Files.WebhookKeys(), "*.key"))
	if err != nil {
		return
	}
	used := make(map[string]bool)
	for id, trigger := range cat.Triggers {
		if trigger.Source == triggers.WebhookSource {
			used[h.webhookKeyPath(id)] = true
		}
	}
	for _, path := range paths {
		if used[path] {
			continue
		}
		if err := os.Remove(path); err != nil {
			log.Printf("delete an unused webhook key: %v", err)
		}
	}
}
