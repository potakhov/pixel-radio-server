// Package server wires the HTTP API, the streaming endpoints, the analyzer's worker API and
// the embedded web player.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/catalog"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
	"github.com/potakhov/pixel-radio-server/internal/web"
)

const (
	sessionCookie = "aip_session"
	sessionTTL    = 90 * 24 * time.Hour
)

// Server owns the HTTP handlers.
type Server struct {
	cfg     config.Config
	version string
	store   *store.Store
	engine  *radio.Engine
	log     *slog.Logger
	catalog *catalog.Service
	logins  *auth.Limiter // per client address
	// per account name; generous, since a family member mistyping shouldn't lock themselves out
	nameLogins *auth.Limiter
	infos      artistInfos  // artist pages' biographies, from the analyzer
	libDoc     libraryCache // the library pages' data, per library load
	scans      scanRequests // the analyzer's scan requests (interval, webhook, admins)
	setup      firstRun     // the one-time code that creates the first account
	covers     sync.Map     // track ID -> embedded cover file in DATA_DIR/covers ("" when the file has none)
}

// New builds a Server. st and engine may be nil for a health-only server (tests).
func New(cfg config.Config, version string, st *store.Store, engine *radio.Engine, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{cfg: cfg, version: version, store: st, engine: engine, log: log,
		logins: auth.NewLimiter(10, 10*time.Minute), nameLogins: auth.NewLimiter(20, time.Hour)}
	if engine != nil {
		s.catalog = &catalog.Service{Library: engine.Library, Log: log}
	}
	s.scans.init()
	return s
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	if s.store == nil {
		return mux
	}

	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("GET /api/setup", s.setupState)
	mux.HandleFunc("POST /api/setup", s.createFirstAccount)
	mux.HandleFunc("POST /api/scan", s.requestScan)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.Handle("GET /api/me", s.authed(s.me))
	mux.Handle("POST /api/me/password", s.authed(s.changePassword))
	mux.Handle("GET /api/me/sessions", s.authed(s.listSessions))
	mux.Handle("DELETE /api/me/sessions/{id}", s.authed(s.deleteSession))
	mux.Handle("GET /api/me/stats", s.authed(s.stats))
	mux.Handle("POST /api/me/hidden-suggestions", s.authed(s.hideSuggestion))
	mux.Handle("DELETE /api/me/hidden-suggestions", s.authed(s.unhideSuggestion))
	mux.Handle("GET /api/admin/users", s.admin(s.listUsers))
	mux.Handle("POST /api/admin/users", s.admin(s.createUser))
	mux.Handle("PATCH /api/admin/users/{id}", s.admin(s.updateUser))
	mux.Handle("DELETE /api/admin/users/{id}", s.admin(s.deleteUser))
	mux.Handle("GET /api/artists", s.authed(s.artists))
	mux.Handle("GET /api/artists/{name}", s.authed(s.artistPage))
	mux.Handle("GET /api/artists/{name}/art/{kind}", s.authed(s.artistArt))
	mux.Handle("GET /api/library", s.authed(s.libraryData))
	mux.Handle("GET /api/activity", s.authed(s.activity))
	mux.Handle("GET /api/catalog", s.authed(s.catalogData))
	mux.Handle("GET /api/stations", s.authed(s.listStations))
	mux.Handle("POST /api/stations", s.authed(s.createStation))
	mux.Handle("GET /api/stations/{id}", s.authed(s.getStation))
	mux.Handle("PATCH /api/stations/{id}", s.authed(s.updateStation))
	mux.Handle("DELETE /api/stations/{id}", s.authed(s.deleteStation))
	mux.Handle("POST /api/stations/{id}/next", s.authed(s.next))
	mux.Handle("POST /api/stations/{id}/events", s.authed(s.events))
	mux.Handle("GET /api/stations/{id}/insight", s.authed(s.stationInsight))
	mux.Handle("POST /api/stations/{id}/replay", s.authed(s.replay))
	mux.Handle("GET /api/account/insight", s.authed(s.accountInsight))
	mux.Handle("PUT /api/account/overrides", s.authed(s.setOverride))
	mux.Handle("DELETE /api/account/overrides", s.authed(s.deleteOverride))
	mux.Handle("DELETE /api/account/kept/{track}", s.authed(s.deleteKeptLike))
	mux.Handle("GET /api/playlists", s.authed(s.listPlaylists))
	mux.Handle("POST /api/playlists", s.authed(s.createPlaylist))
	mux.Handle("GET /api/playlists/contains", s.authed(s.playlistsContaining))
	mux.Handle("GET /api/playlists/{id}", s.authed(s.getPlaylist))
	mux.Handle("PATCH /api/playlists/{id}", s.authed(s.updatePlaylist))
	mux.Handle("DELETE /api/playlists/{id}", s.authed(s.deletePlaylist))
	mux.Handle("POST /api/playlists/{id}/items", s.authed(s.addToPlaylist))
	mux.Handle("DELETE /api/playlists/{id}/items/{item}", s.authed(s.removeFromPlaylist))
	mux.Handle("POST /api/playlists/{id}/items/remove", s.authed(s.removeItems))
	mux.Handle("POST /api/playlists/{id}/items/{item}/move", s.authed(s.movePlaylistItem))
	mux.Handle("POST /api/playlists/{id}/items/{item}/freeze", s.authed(s.freezePlaylistItem))
	mux.Handle("PUT /api/playlists/{id}/cursor", s.authed(s.setPlaylistCursor))
	mux.Handle("POST /api/playlists/{id}/events", s.authed(s.playlistEvents))
	mux.Handle("GET /api/queue", s.authed(s.getQueue))
	mux.Handle("PUT /api/queue", s.authed(s.playQueue))
	mux.Handle("DELETE /api/queue", s.authed(s.clearQueue))
	mux.Handle("POST /api/queue/items", s.authed(s.addToQueue))
	mux.Handle("POST /api/queue/save", s.authed(s.saveQueue))
	mux.Handle("GET /api/tracks/{id}/stream", s.authed(s.stream))
	mux.Handle("GET /api/tracks/{id}/cover", s.authed(s.cover))

	mux.Handle("POST /internal/tracks", s.worker(s.importTracks))
	mux.Handle("POST /internal/projection", s.worker(s.importProjection))
	mux.Handle("POST /internal/commit", s.worker(s.commitImport))
	mux.Handle("POST /internal/graph", s.worker(s.importGraph))
	mux.Handle("POST /internal/artists", s.worker(s.importArtists))
	mux.Handle("POST /internal/activity", s.worker(s.postActivity))
	mux.Handle("GET /internal/scan", s.worker(s.waitForScan))

	static, _ := fs.Sub(web.Static, "static")
	files := http.FileServerFS(static)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		files.ServeHTTP(w, r)
	}))
	return mux
}

// healthz reports liveness, whether the music folder is there (and not empty) and whether a library is loaded.
// It answers 200 even when the music is missing, so a NAS outage doesn't restart-loop the container.
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	body := map[string]any{"status": "ok", "version": s.version, "music": musicMounted(s.cfg.MusicRoot)}
	if s.engine != nil {
		if lib := s.engine.Library(); lib != nil {
			body["tracks"] = len(lib.Tracks)
		} else {
			body["tracks"] = 0
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, body)
}

// musicMounted: the music folder exists and has something in it (an unmounted share is an empty directory).
func musicMounted(root string) bool {
	f, err := os.Open(root)
	if err != nil {
		return false
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) > 0
}

// ---------------------------------------------------------------- auth

type ctxKey struct{}
type sessionKey struct{}

func userFrom(r *http.Request) store.User { return r.Context().Value(ctxKey{}).(store.User) }

// sessionToken is the caller's session token: "Authorization: Bearer …" (apps) or the session cookie (web).
func sessionToken(r *http.Request) string {
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		return c.Value
	}
	return ""
}

func (s *Server) authed(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := sessionToken(r)
		if token == "" {
			httpError(w, http.StatusUnauthorized, "sign in first")
			return
		}
		hash := auth.HashToken(token)
		u, err := s.store.SessionUser(r.Context(), hash, sessionTTL)
		if err != nil {
			httpError(w, http.StatusUnauthorized, "sign in first")
			return
		}
		ctx := context.WithValue(context.WithValue(r.Context(), ctxKey{}, u), sessionKey{}, hash)
		h(w, r.WithContext(ctx))
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.logins.Allow(s.clientIP(r)) {
		httpError(w, http.StatusTooManyRequests, "too many attempts, try again in a few minutes")
		return
	}
	var req struct {
		Name, Password string
		Device         string // an app names itself ("Alex's iPhone") and gets a bearer token back
	}
	if !readJSON(w, r, &req, 4<<10) {
		return
	}
	req.Device = strings.TrimSpace(req.Device)
	if len([]rune(req.Device)) > 60 {
		httpError(w, http.StatusBadRequest, "device name: 60 characters at most")
		return
	}
	// a second limit per account name, so rotating addresses doesn't buy unlimited guesses. It counts wrong
	// passwords only: signing in doesn't use it up. Sessions already open are never affected.
	nameKey := strings.ToLower(strings.TrimSpace(req.Name))
	if s.nameLogins.Blocked(nameKey) {
		httpError(w, http.StatusTooManyRequests, "too many attempts for this account, try again later")
		return
	}
	u, err := s.store.UserByName(r.Context(), strings.TrimSpace(req.Name))
	ok := false
	if err != nil {
		auth.VerifyNobody(req.Password) // as slow as a wrong password: the timing doesn't reveal the name exists
	} else {
		ok = auth.VerifyPassword(u.PWHash, req.Password)
	}
	if !ok {
		s.nameLogins.Allow(nameKey)
		s.log.Warn("login failed", "name", req.Name, "ip", s.clientIP(r), "xff", r.Header.Get("X-Forwarded-For"))
		httpError(w, http.StatusUnauthorized, "wrong name or password")
		return
	}
	s.log.Info("login", "name", u.Name, "ip", s.clientIP(r), "device", req.Device)
	token, hash, err := auth.NewToken()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.startSession(w, r, u, token, hash, req.Device)
}

// startSession stores a new session and answers the sign-in: a bearer token for an app (it named its device), a
// cookie for the web.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, u store.User, token, hash, device string) {
	if err := s.store.CreateSession(r.Context(), hash, u.ID, sessionTTL, r.UserAgent(), device); err != nil {
		s.fail(w, err)
		return
	}
	body := map[string]any{"name": u.Name, "is_admin": u.IsAdmin}
	if device != "" {
		// an app keeps the token and sends it as a bearer; no cookie, so a web view in the app keeps its own
		body["token"] = token
	} else {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", MaxAge: int(sessionTTL.Seconds()),
			HttpOnly: true, Secure: s.https(r), SameSite: http.SameSiteLaxMode})
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if t := sessionToken(r); t != "" {
		_ = s.store.DeleteSession(r.Context(), auth.HashToken(t))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.https(r), SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	writeJSON(w, http.StatusOK, map[string]any{"name": u.Name, "is_admin": u.IsAdmin})
}

// worker guards the analyzer's API: the worker token, and only from a private address (the server may be reachable
// from the internet through a proxy).
func (s *Server) worker(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.WorkerToken == "" {
			httpError(w, http.StatusNotFound, "worker API disabled")
			return
		}
		ip := net.ParseIP(s.clientIP(r))
		if viaCloudflare(r) || ip == nil || !(ip.IsPrivate() || ip.IsLoopback()) {
			httpError(w, http.StatusForbidden, "worker API is LAN-only")
			return
		}
		if !bearer(r, s.cfg.WorkerToken) {
			httpError(w, http.StatusUnauthorized, "bad worker token")
			return
		}
		h(w, r)
	})
}

// bearer reports whether the request carries "Authorization: Bearer <token>" (compared in constant time).
func bearer(r *http.Request, token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
}

// Client addresses. Behind reverse proxies (TRUSTED_PROXIES), each proxy appends the address it received the
// connection from to X-Forwarded-For. So the rightmost entry that isn't one of the trusted proxies is the client,
// whatever the visitor put in the header themselves. Without trusted proxies, or when the connection doesn't come
// from one, the header is ignored.

// viaCloudflare reports whether the request came in through Cloudflare. Only used to refuse the worker API: a LAN
// client forging the header just locks itself out.
func viaCloudflare(r *http.Request) bool { return r.Header.Get("CF-Connecting-IP") != "" }

// trusted: loopback, or one of TRUSTED_PROXIES.
func (s *Server) trusted(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	for _, n := range s.cfg.TrustedProxies {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func peer(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// clientIP is the best address for the request's origin (see above).
func (s *Server) clientIP(r *http.Request) string {
	p := peer(r)
	if !s.trusted(net.ParseIP(p)) {
		return p
	}
	var hops []string
	for _, h := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(h, ",") {
			if q := strings.TrimSpace(part); q != "" {
				hops = append(hops, q)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		if !s.trusted(net.ParseIP(hops[i])) {
			return hops[i]
		}
	}
	return p
}

// https reports whether the browser reached us over HTTPS: directly, or through a trusted proxy that says so. The
// session cookie is Secure only then, so signing in over plain http on the LAN works.
func (s *Server) https(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return s.trusted(net.ParseIP(peer(r))) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// ---------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		httpError(w, http.StatusNotFound, "not found")
	case errors.Is(err, radio.ErrNoLibrary):
		httpError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, radio.ErrDry):
		httpError(w, http.StatusConflict, err.Error())
	default:
		s.log.Error("request failed", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
	}
}

// bodyTimeout bounds how long a request body may take to arrive (a big analyzer upload gets bigBodyTimeout), so a
// client trickling bytes can't hold a connection and a handler forever.
var bodyTimeout, bigBodyTimeout = 30 * time.Second, 10 * time.Minute

// limitBody caps the request body at limit bytes and at its time to arrive.
func limitBody(w http.ResponseWriter, r *http.Request, limit int64) io.Reader {
	d := bodyTimeout
	if limit > 1<<20 {
		d = bigBodyTimeout
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(d)) // unsupported in tests' recorders
	return http.MaxBytesReader(w, r.Body, limit)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(limitBody(w, r, limit))
	if err := dec.Decode(v); err != nil {
		httpError(w, http.StatusBadRequest, "bad request body: "+err.Error())
		return false
	}
	return true
}
