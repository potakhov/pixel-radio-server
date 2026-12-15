package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// stats: GET /api/me/stats, the Account page's "Your listening": the last week and month, and suggested artists.
func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	st, err := s.engine.Stats(r.Context(), userFrom(r), time.Now())
	if errors.Is(err, radio.ErrNoLibrary) {
		httpError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// hideSuggestion: POST /api/me/hidden-suggestions {name, mbid}, "not interested" in a suggested artist. Idempotent.
func (s *Server) hideSuggestion(w http.ResponseWriter, r *http.Request) {
	var in store.Hidden
	if !readJSON(w, r, &in, 4<<10) {
		return
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" || len(in.Name) > 400 || len(in.MBID) > 64 {
		httpError(w, http.StatusBadRequest, "name required")
		return
	}
	if err := s.store.HideSuggestion(r.Context(), userFrom(r).ID, in); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// unhideSuggestion: DELETE /api/me/hidden-suggestions {name}, suggest the artist again.
func (s *Server) unhideSuggestion(w http.ResponseWriter, r *http.Request) {
	var in store.Hidden
	if !readJSON(w, r, &in, 4<<10) {
		return
	}
	if err := s.store.UnhideSuggestion(r.Context(), userFrom(r).ID, in.Name); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
