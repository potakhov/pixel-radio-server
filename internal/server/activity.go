package server

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
)

// What the analyzer did, for the people running the server and the tools they connect: every run that
// found work, each failure streak once, each recovery, new artists it couldn't confirm. The analyzer reports them
// (POST /internal/activity); any signed-in account reads them (GET /api/activity), newest first or after an ID.

var activityKind = regexp.MustCompile(`^[a-z][a-z_]{0,39}$`)

// postActivity records one event from the analyzer: {"kind": "analysis_done", "data": {...}}.
func (s *Server) postActivity(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind string          `json:"kind"`
		Data json.RawMessage `json:"data"`
	}
	if !readJSON(w, r, &req, 64<<10) {
		return
	}
	if !activityKind.MatchString(req.Kind) {
		httpError(w, http.StatusBadRequest, "kind: lowercase letters and _, at most 40")
		return
	}
	var obj map[string]any
	if len(req.Data) == 0 {
		req.Data = json.RawMessage("{}")
	} else if json.Unmarshal(req.Data, &obj) != nil || obj == nil {
		httpError(w, http.StatusBadRequest, "data: a JSON object")
		return
	}
	id, err := s.store.AddActivity(r.Context(), req.Kind, req.Data)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

// activity lists events: ?after=ID gives those after it, oldest first (up to ?limit, default 100); without after,
// the newest ?limit (default 50), still oldest first.
func (s *Server) activity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, err := strconv.ParseInt(q.Get("after"), 10, 64)
	newest := q.Get("after") == ""
	if !newest && (err != nil || after < 0) {
		httpError(w, http.StatusBadRequest, "after: an event ID")
		return
	}
	limit := 100
	if newest {
		limit = 50
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > 500 {
			httpError(w, http.StatusBadRequest, "limit: 1 to 500")
			return
		}
		limit = n
	}
	events, err := s.store.ActivitySince(r.Context(), after, limit, newest)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}
