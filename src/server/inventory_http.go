package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Digger-GmbH/govel-syncio/src/syncio"
)

const inventoryRunTimeout = 15 * time.Minute

// inventoryJobs is the in-process result of the latest inventory click.
// One replica serves the Syncio UI, and the result only needs to outlive that click.
type inventoryJobs struct {
	mu   sync.Mutex
	runs map[string]*inventoryJob
}

type inventoryJob struct {
	running bool
	result  *syncio.InventoryResult
	err     string
}

func inventoryKey(connectionID string, dryRun bool) string {
	if dryRun {
		return connectionID + "|dry"
	}
	return connectionID + "|live"
}

// startInventory records the click and runs the sync off the request context.
// A second click while the first is still going reuses that run.
func (h *HTTPServer) startInventory(connectionID string, dryRun bool) {
	key := inventoryKey(connectionID, dryRun)
	h.inventory.mu.Lock()
	if h.inventory.runs == nil {
		h.inventory.runs = map[string]*inventoryJob{}
	}
	if cur := h.inventory.runs[key]; cur != nil && cur.running {
		h.inventory.mu.Unlock()
		return
	}
	h.inventory.runs[key] = &inventoryJob{running: true}
	h.inventory.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), inventoryRunTimeout)
		defer cancel()
		res, err := h.Engine.SyncInventory(ctx, connectionID, dryRun)
		h.inventory.mu.Lock()
		defer h.inventory.mu.Unlock()
		job := h.inventory.runs[key]
		if job == nil {
			job = &inventoryJob{}
			h.inventory.runs[key] = job
		}
		job.running = false
		job.result = res
		job.err = ""
		if err != nil {
			job.err = syncio.ReadableFailure(err.Error())
		}
	}()
}

func (h *HTTPServer) writeInventoryStatus(w http.ResponseWriter, r *http.Request) {
	connectionID := strings.TrimSpace(r.URL.Query().Get("connection_id"))
	if connectionID == "" {
		writeErr(w, http.StatusBadRequest, "connection_id is required")
		return
	}
	dryRun := r.URL.Query().Get("dry_run") == "true" || r.URL.Query().Get("dry_run") == "1"
	key := inventoryKey(connectionID, dryRun)
	h.inventory.mu.Lock()
	job := h.inventory.runs[key]
	var (
		running bool
		errMsg  string
		result  *syncio.InventoryResult
	)
	if job != nil {
		running = job.running
		errMsg = job.err
		result = job.result
	}
	h.inventory.mu.Unlock()
	if job == nil {
		writeErr(w, http.StatusNotFound, "no inventory run for this connection")
		return
	}
	if running {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":        "running",
			"connection_id": connectionID,
			"dry_run":       dryRun,
		})
		return
	}
	if errMsg != "" {
		writeErr(w, http.StatusBadRequest, errMsg)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
