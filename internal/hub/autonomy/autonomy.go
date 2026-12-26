// Package autonomy holds the kill switch of what happens without a person.
package autonomy

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/signals"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

// Switch pauses and resumes the autonomy of a hub.
type Switch struct {
	Store  storage.Store
	Notify *signals.Notifier
	// Lock keeps an automatic decision and the kill switch apart: a decision
	// holds it for reading.
	Lock sync.RWMutex
}

// MaxPauseReasonBytes bounds the free-text reason of an operator pause.
const MaxPauseReasonBytes = 200

// PauseAutonomy turns the kill switch on: until ResumeAutonomy the hub takes
// no automatic approval decision, wakes no coordinator, admits no trigger
// item and takes no task an agent submits. What a person asks for still works.
// No automatic decision is in progress once it returns.
func (h *Switch) PauseAutonomy(ctx context.Context, reason string) error {
	reason = strings.TrimSpace(reason)
	if len(reason) > MaxPauseReasonBytes {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("reason is longer than %d bytes", MaxPauseReasonBytes)}
	}
	h.Lock.Lock()
	defer h.Lock.Unlock()
	return h.Store.SetAutonomy(ctx, true, storage.Autonomy{By: "operator", Why: reason})
}

// ResumeAutonomy turns the kill switch off. Approvals left pending stay with
// a person.
func (h *Switch) ResumeAutonomy(ctx context.Context) error {
	err := h.Store.SetAutonomy(ctx, false, storage.Autonomy{By: "operator"})
	if err == nil {
		h.Notify.Signal()
	}
	return err
}

// AutonomyPaused reports the kill switch. An unreadable state counts as
// paused.
func (h *Switch) AutonomyPaused(ctx context.Context) bool {
	status, err := h.Store.HubStatus(ctx)
	return err != nil || status.AutonomyPaused != nil
}
