package server

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

var userNameRE = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,39}$`)

// admin wraps authed and requires the admin flag.
func (s *Server) admin(h http.HandlerFunc) http.Handler {
	return s.authed(func(w http.ResponseWriter, r *http.Request) {
		if !userFrom(r).IsAdmin {
			httpError(w, http.StatusForbidden, "admins only")
			return
		}
		h(w, r)
	})
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.UserRows(r.Context(), time.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, users)
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Password string `json:"password"`
		IsAdmin  bool   `json:"is_admin"`
	}
	if !readJSON(w, r, &req, 4<<10) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if !userNameRE.MatchString(name) {
		httpError(w, http.StatusBadRequest, "names are 1–40 letters, digits, spaces, dots, dashes or underscores")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.store.UserByName(r.Context(), name); err == nil {
		httpError(w, http.StatusConflict, "that name is taken")
		return
	}
	id, err := s.store.CreateUser(r.Context(), name, hash, req.IsAdmin)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.log.Info("user created", "by", userFrom(r).Name, "name", name, "admin", req.IsAdmin)
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": name, "is_admin": req.IsAdmin})
}

func (s *Server) targetUser(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpError(w, http.StatusBadRequest, "bad user id")
		return store.User{}, false
	}
	u, err := s.store.UserByID(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return u, false
	}
	return u, true
}

// lastAdmin reports whether u is the only admin left.
func (s *Server) lastAdmin(r *http.Request, u store.User) (bool, error) {
	if !u.IsAdmin {
		return false, nil
	}
	n, err := s.store.CountAdmins(r.Context())
	return n <= 1, err
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.targetUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Password *string `json:"password"`
		IsAdmin  *bool   `json:"is_admin"`
	}
	if !readJSON(w, r, &req, 4<<10) {
		return
	}
	if req.IsAdmin != nil && !*req.IsAdmin {
		last, err := s.lastAdmin(r, u)
		if err != nil {
			s.fail(w, err)
			return
		}
		if last {
			httpError(w, http.StatusConflict, "this is the last admin; make someone else an admin first")
			return
		}
	}
	if req.Password != nil {
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			httpError(w, http.StatusBadRequest, err.Error())
			return
		}
		keep := ""
		if u.ID == userFrom(r).ID {
			keep = s.sessionHash(r)
		}
		if err := s.store.SetPasswordByID(r.Context(), u.ID, hash, keep); err != nil {
			s.fail(w, err)
			return
		}
	}
	if req.IsAdmin != nil {
		if err := s.store.SetAdmin(r.Context(), u.ID, *req.IsAdmin); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.log.Info("user updated", "by", userFrom(r).Name, "name", u.Name, "password", req.Password != nil, "admin", req.IsAdmin)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.targetUser(w, r)
	if !ok {
		return
	}
	if u.ID == userFrom(r).ID {
		httpError(w, http.StatusConflict, "you can't delete your own account")
		return
	}
	last, err := s.lastAdmin(r, u)
	if err != nil {
		s.fail(w, err)
		return
	}
	if last {
		httpError(w, http.StatusConflict, "this is the last admin")
		return
	}
	if err := s.store.DeleteUser(r.Context(), u.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.engine.ForgetUser(u.ID)
	s.log.Info("user deleted", "by", userFrom(r).Name, "name", u.Name)
	w.WriteHeader(http.StatusNoContent)
}

// changePassword lets any signed-in user change their own password (current one required).
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !readJSON(w, r, &req, 4<<10) {
		return
	}
	if !s.logins.Allow(s.clientIP(r)) {
		httpError(w, http.StatusTooManyRequests, "too many attempts, try again in a few minutes")
		return
	}
	u, err := s.store.UserByID(r.Context(), userFrom(r).ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !auth.VerifyPassword(u.PWHash, req.Current) {
		httpError(w, http.StatusForbidden, "the current password is wrong")
		return
	}
	hash, err := auth.HashPassword(req.New)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.SetPasswordByID(r.Context(), u.ID, hash, s.sessionHash(r)); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sessionHash is the hash of the caller's session token (set by authed).
func (s *Server) sessionHash(r *http.Request) string {
	h, _ := r.Context().Value(sessionKey{}).(string)
	return h
}

// listSessions shows where the caller is signed in: browsers and app devices.
func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.Sessions(r.Context(), userFrom(r).ID, s.sessionHash(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// deleteSession signs one of the caller's sessions out (a lost phone, an old browser).
func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteUserSession(r.Context(), userFrom(r).ID, r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
