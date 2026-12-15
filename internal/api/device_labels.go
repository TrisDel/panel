package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* Devices' names and kinds as people gave them (1.197.0; design/
 * appliances.md, decision 390). Read by every page that names a device;
 * given by who may give devices away (core.user.write), as "Belongs to"
 * is. Applied here too, where the panel names devices itself: the
 * household page, a person's drawer on the Accounts page. */

// handleDeviceLabels is GET /api/device-labels: {labels: {mac: label}, kinds}.
func (s *Server) handleDeviceLabels(w http.ResponseWriter, r *http.Request) {
	labels, err := s.cfg.Store.DeviceLabels(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "labels_failed", "The devices' names could not be read.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"labels": labels, "kinds": store.DeviceKinds})
}

// handleDeviceLabel is POST /api/device-label: {mac, name, kind}; both empty takes it away.
func (s *Server) handleDeviceLabel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC  string `json:"mac"`
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	u := httpx.User(r.Context())
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	if err := s.cfg.Store.SetDeviceLabel(r.Context(), mac, req.Name, req.Kind, u.Username, time.Now()); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
		return
	}
	detail := strings.TrimSpace(req.Name)
	if k := store.KindWords(req.Kind); k != "" {
		detail = strings.TrimSpace(detail + " (" + k + ")")
	}
	if detail == "" {
		detail = "its own name again"
	}
	s.hhAudit(r, "core.device.label", mac, detail, true, "")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* labelOf is how the panel names a device: the name given, else the kind
 * given, else "" (the caller's own guess). */
func labelOf(l store.DeviceLabel) string {
	if l.Name != "" {
		return l.Name
	}
	return store.KindWords(l.Kind)
}

// givenLabels is every label given, or none when they cannot be read.
func (s *Server) givenLabels(ctx context.Context) map[string]store.DeviceLabel {
	l, err := s.cfg.Store.DeviceLabels(ctx)
	if err != nil {
		return map[string]store.DeviceLabel{}
	}
	return l
}
