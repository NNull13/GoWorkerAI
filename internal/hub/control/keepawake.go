package control

import (
	"context"
)

// KeepAwakeNeeded reports whether the active revision requests a power
// assertion and there is work holding a slot or queued with dispatch enabled.
func (h *Control) KeepAwakeNeeded(ctx context.Context) (bool, error) {
	status, err := h.Status(ctx)
	if err != nil {
		return false, err
	}
	if status.Revision == nil || (len(status.ActiveTasks) == 0 && (status.Paused || status.Queued == 0)) {
		return false, nil
	}

	// Use the revision from the status snapshot so concurrent publication
	// cannot mix dispatch state from one revision with policy from another.
	revision, err := h.Store.Revision(ctx, *status.Revision)
	if err != nil {
		return false, err
	}
	catalog, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return false, err
	}
	return catalog.KeepAwake, nil
}
