package handlers

import (
	"net/http"

	"github.com/jryannel/json-server-go/internal/store"
)

type Admin struct {
	Store *store.Store
}

func NewAdmin(s *store.Store) *Admin { return &Admin{Store: s} }

// Reset restores the store to the seed snapshot captured at startup.
// Useful for autonomous test loops between scenarios.
func (h *Admin) Reset(w http.ResponseWriter, _ *http.Request) {
	if err := h.Store.Reset(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": "reset"})
}

// Snapshot dumps the current store state as JSON.
func (h *Admin) Snapshot(w http.ResponseWriter, _ *http.Request) {
	raw, err := h.Store.Snapshot()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// Health is a liveness probe.
func Health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}
