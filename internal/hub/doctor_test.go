package hub_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

func TestDoctorConfigUsesTheActiveCatalog(t *testing.T) {
	t.Parallel()
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Specs: hubtest.Adapters(), StateDir: t.TempDir()})
	invalid, err := db.Publish(t.Context(), "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.DoctorConfig(t.Context()); err == nil {
		t.Fatal("doctor accepted an invalid revision")
	}

	root := filepath.Join(t.TempDir(), "missing")
	data := []byte(strings.Replace(previewConfig, `"/repo"`, strconv.Quote(root), 1))
	published, err := db.Publish(t.Context(), invalid.ID, data, storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	revision, rows, err := h.DoctorConfig(t.Context())
	if err != nil || revision.ID != published.ID || len(rows) != 1 {
		t.Fatalf("doctor = %q, %+v, %v", revision.ID, rows, err)
	}
	if row := rows[0]; row.Project != "repo" || row.Folder != root || row.OK || !strings.Contains(row.Status, "folder does not exist") {
		t.Fatalf("project diagnostic = %+v", row)
	}
}
