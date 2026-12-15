package api

import (
	"encoding/json"
	"net/http"

	"panel/internal/httpx"
)

/* Sharing the line fairly (1.149.0; design/appliances.md, decision 228):
 * the Network page's "Sharing the line" card and each device's priority,
 * in its drawer. Seen by whoever sees the Network page (net.access);
 * changed by whoever may change a device's internet -- the same people
 * who may pause one (core.device.priority, administrators). The broker
 * keeps the choice and puts it in place (core.shaping.*). */

const permPriority = "core.device.priority"

func (s *Server) handleShapingState(w http.ResponseWriter, r *http.Request) {
	s.forwardVerb(w, r, "core.shaping.state", map[string]any{})
}

// forwardBody passes the request's JSON object to a verb as its arguments.
func (s *Server) forwardBody(verb string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var args json.RawMessage
		if !httpx.DecodeJSON(w, r, &args) {
			return
		}
		s.forwardVerb(w, r, verb, args)
	}
}
