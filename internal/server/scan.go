package server

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/auth"
)

// Scans of the music folder. The analyzer does them; the server only says when. A scan is asked for every
// SCAN_INTERVAL, by a script calling the webhook (POST /api/scan with SCAN_TOKEN, say at the end of an import), or by
// an admin in the web. The analyzer waits on GET /internal/scan and scans whenever the count moves on.

type scanRequests struct {
	mu      sync.Mutex
	seq     int64
	epoch   string        // this server process: a restarted server's count starts again
	changed chan struct{} // closed when seq moves on
	last    time.Time
	by      string
}

func (q *scanRequests) init() {
	q.changed = make(chan struct{})
	q.epoch = strconv.FormatInt(time.Now().UnixNano(), 36)
}

// request asks for a scan; requests that come before the analyzer has looked count once.
func (q *scanRequests) request(by string) int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.seq++
	q.last, q.by = time.Now(), by
	close(q.changed)
	q.changed = make(chan struct{})
	return q.seq
}

func (q *scanRequests) state() (int64, string, <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.seq, q.epoch, q.changed
}

// ScanTimer asks for a scan every SCAN_INTERVAL until ctx ends.
func (s *Server) ScanTimer(ctx context.Context) {
	if s.cfg.ScanInterval <= 0 {
		return
	}
	t := time.NewTicker(s.cfg.ScanInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.scans.request("interval")
		}
	}
}

// requestScan is the webhook: the scan token as a bearer, or a signed-in admin.
func (s *Server) requestScan(w http.ResponseWriter, r *http.Request) {
	by := ""
	if bearer(r, s.cfg.ScanToken) {
		by = "webhook"
	} else if t := sessionToken(r); t != "" {
		if u, err := s.store.SessionUser(r.Context(), auth.HashToken(t), sessionTTL); err == nil && u.IsAdmin {
			by = u.Name
		}
	}
	if by == "" {
		httpError(w, http.StatusUnauthorized, "a scan needs the scan token (SCAN_TOKEN) or an admin's session")
		return
	}
	seq := s.scans.request(by)
	s.log.Info("scan requested", "by", by, "seq", seq)
	writeJSON(w, http.StatusAccepted, map[string]any{"requested": seq})
}

// waitForScan (analyzer): ?after=N answers {seq, epoch} as soon as the count passes N, or after 50 s with the count
// as it is.
func (s *Server) waitForScan(w http.ResponseWriter, r *http.Request) {
	after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil {
		after = -1
	}
	seq, epoch, changed := s.scans.state()
	if seq <= after && r.URL.Query().Get("epoch") == epoch {
		select {
		case <-changed:
		case <-time.After(50 * time.Second):
		case <-r.Context().Done():
			return
		}
		seq, epoch, _ = s.scans.state()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"seq": seq, "epoch": epoch, "interval": int(s.cfg.ScanInterval.Seconds())})
}
