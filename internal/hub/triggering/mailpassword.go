package triggering

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// maxMailPassword bounds the password of a mailbox.
const maxMailPassword = 256

// SetTriggerPassword signs in to the mailbox of a mail trigger and keeps the
// password when the server accepts it. The password goes to a file that only
// the user of the daemon can read, and nothing returns or logs it.
func (h *Poller) SetTriggerPassword(ctx context.Context, id, password string) error {
	cat, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil {
		return err
	}
	trigger, ok := cat.Triggers[id]
	if !ok {
		return storage.ErrNotFound
	}
	if trigger.Mail == nil {
		return &fault.Error{Kind: fault.InputInvalid, Err: errors.New("only mail triggers have a password")}
	}
	password = strings.TrimSpace(password)
	if password == "" || len(password) > maxMailPassword {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("password must have 1 to %d bytes", maxMailPassword)}
	}
	if err := h.mailbox(trigger.Mail).WithPassword(password).Check(ctx); err != nil {
		return &fault.Error{Kind: fault.InputInvalid, Err: err}
	}

	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	if err := os.MkdirAll(h.Files.MailPasswords(), 0o700); err != nil {
		return err
	}
	// The file is private from its creation.
	if err := statedir.WriteFile(h.mailPasswordPath(trigger.Mail), []byte(password)); err != nil {
		return err
	}
	// The next poll need not wait for the retry of the last failure.
	state, err := h.Store.TriggerState(ctx, id)
	if err != nil {
		return err
	}
	recovered := recovery(state)
	state.NextPollAt, state.LastError, state.Failures = nil, "", 0
	return h.Store.SaveTrigger(ctx, &state, recovered...)
}

// mailbox prepares a mail source with the password that the hub keeps, if any.
func (h *Poller) mailbox(m *mail.Mailbox) *mail.Mailbox {
	m = m.WithOpener(h.OpenMail)
	// A missing password makes the poll say so.
	password, err := os.ReadFile(h.mailPasswordPath(m))
	if err != nil {
		return m
	}
	return m.WithPassword(string(password))
}

// mailPasswordPath depends on the address and on the server, so a change of
// the server never sends it the password of another.
func (h *Poller) mailPasswordPath(m *mail.Mailbox) string {
	sum := sha256.Sum256([]byte(m.Account()))
	return filepath.Join(h.Files.MailPasswords(), hex.EncodeToString(sum[:16]))
}

// PruneMailPasswords deletes the passwords that no trigger uses anymore.
func (h *Poller) PruneMailPasswords(cat workflows.Catalog) {
	if h.Files.Root == "" {
		return
	}
	entries, err := os.ReadDir(h.Files.MailPasswords())
	if err != nil {
		return
	}
	used := make(map[string]bool)
	for _, t := range cat.Triggers {
		if t.Mail != nil {
			used[h.mailPasswordPath(t.Mail)] = true
		}
	}
	for _, entry := range entries {
		path := filepath.Join(h.Files.MailPasswords(), entry.Name())
		if used[path] {
			continue
		}
		if err := os.Remove(path); err != nil {
			log.Printf("delete an unused mail password: %v", err)
		}
	}
}
