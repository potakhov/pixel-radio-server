package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// First-run setup: a server with no accounts shows "Create the first account" instead of the sign-in page. Whoever
// reaches the page first could take the server, so it asks for a one-time code that the server prints in its log
// (docker logs) when it starts without accounts. The account it creates is an admin.

type firstRun struct {
	mu   sync.Mutex
	code string // "" once used, or when there were accounts at start
}

const setupAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // no 0/O, 1/I/L

// PrepareSetup makes the one-time code when there are no accounts; "" when there are.
func (s *Server) PrepareSetup(ctx context.Context) (string, error) {
	has, err := s.store.HasUsers(ctx)
	if err != nil || has {
		return "", err
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = setupAlphabet[int(b[i])%len(setupAlphabet)]
	}
	code := string(b[:4]) + "-" + string(b[4:])
	s.setup.mu.Lock()
	s.setup.code = code
	s.setup.mu.Unlock()
	return code, nil
}

func normalizeCode(c string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(c)))
}

// setupState: {"needed": true} while the server has no accounts.
func (s *Server) setupState(w http.ResponseWriter, r *http.Request) {
	has, err := s.store.HasUsers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]bool{"needed": !has})
}

// createFirstAccount: {code, name, password[, device]} makes the first account, an admin, and signs it in.
func (s *Server) createFirstAccount(w http.ResponseWriter, r *http.Request) {
	if !s.logins.Allow(s.clientIP(r)) {
		httpError(w, http.StatusTooManyRequests, "too many attempts, try again in a few minutes")
		return
	}
	var req struct {
		Code, Name, Password, Device string
	}
	if !readJSON(w, r, &req, 4<<10) {
		return
	}
	s.setup.mu.Lock()
	code := s.setup.code
	s.setup.mu.Unlock()
	if code == "" {
		httpError(w, http.StatusConflict, "this server has accounts already: sign in")
		return
	}
	if subtle.ConstantTimeCompare([]byte(normalizeCode(req.Code)), []byte(normalizeCode(code))) != 1 {
		s.log.Warn("first-run setup: wrong code", "ip", s.clientIP(r))
		httpError(w, http.StatusForbidden, "wrong setup code: it is in the server's log")
		return
	}
	name := strings.TrimSpace(req.Name)
	if !userNameRE.MatchString(name) {
		httpError(w, http.StatusBadRequest, "names are 1–40 letters, digits, spaces, dots, dashes or underscores")
		return
	}
	req.Device = strings.TrimSpace(req.Device)
	if len([]rune(req.Device)) > 60 {
		httpError(w, http.StatusBadRequest, "device name: 60 characters at most")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := s.store.CreateFirstUser(r.Context(), name, hash)
	if errors.Is(err, store.ErrHasUsers) {
		httpError(w, http.StatusConflict, "this server has accounts already: sign in")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.setup.mu.Lock()
	s.setup.code = ""
	s.setup.mu.Unlock()
	s.log.Info("first account created", "name", name, "ip", s.clientIP(r))
	token, th, err := auth.NewToken()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.startSession(w, r, store.User{ID: id, Name: name, IsAdmin: true}, token, th, req.Device)
}
