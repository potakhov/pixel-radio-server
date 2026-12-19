package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/potakhov/pixel-radio-server/internal/catalog"
)

// catalogData serves the catalog page's data (internal/catalog), gzipped when the client takes it and
// with an ETag, so a repeat visit costs a 304.
func (s *Server) catalogData(w http.ResponseWriter, r *http.Request) {
	p, err := s.catalog.Get()
	if errors.Is(err, catalog.ErrNoCatalog) {
		httpError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	h := w.Header()
	h.Set("ETag", p.ETag)
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Vary", "Accept-Encoding")
	if r.Header.Get("If-None-Match") == p.ETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		w.Write(p.Gzip)
		return
	}
	w.Write(p.JSON)
}
