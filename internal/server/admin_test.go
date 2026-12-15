package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

type client struct {
	t      *testing.T
	h      http.Handler
	cookie *http.Cookie
}

func (c *client) do(method, path string, body any) *httptest.ResponseRecorder {
	c.t.Helper()
	var b bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&b).Encode(body)
	}
	r := httptest.NewRequest(method, path, &b)
	r.RemoteAddr = "127.0.0.1:1"
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, r)
	return rec
}

func (c *client) login(name, pw string) int {
	rec := c.do("POST", "/api/login", map[string]string{"name": name, "password": pw})
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == sessionCookie {
			c.cookie = ck
		}
	}
	return rec.Code
}

func TestAdminUsers(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, _ := auth.HashPassword("adminpass1")
	if _, err := st.CreateUser(context.Background(), "alex", h, true); err != nil {
		t.Fatal(err)
	}
	srv := New(config.Config{}, "test", st, radio.NewEngine(st, nil), nil).Handler()

	admin := &client{t: t, h: srv}
	if code := admin.login("alex", "adminpass1"); code != 200 {
		t.Fatalf("admin login: %d", code)
	}
	if rec := admin.do("POST", "/api/admin/users", map[string]any{"name": "Wife", "password": "short"}); rec.Code != 400 {
		t.Fatalf("short password accepted: %d", rec.Code)
	}
	if rec := admin.do("POST", "/api/admin/users", map[string]any{"name": "Wife", "password": "wifepass12"}); rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := admin.do("POST", "/api/admin/users", map[string]any{"name": "wife", "password": "wifepass12"}); rec.Code != 409 {
		t.Fatalf("duplicate name (case-insensitive) accepted: %d", rec.Code)
	}
	var users []store.UserRow
	_ = json.Unmarshal(admin.do("GET", "/api/admin/users", nil).Body.Bytes(), &users)
	if len(users) != 2 {
		t.Fatalf("users: %+v", users)
	}
	var wife, me store.UserRow
	for _, u := range users {
		if u.Name == "Wife" {
			wife = u
		} else {
			me = u
		}
	}

	// a non-admin can't reach the admin API, but can change their own password
	w := &client{t: t, h: srv}
	if code := w.login("wife", "wifepass12"); code != 200 {
		t.Fatalf("wife login: %d", code)
	}
	if rec := w.do("GET", "/api/admin/users", nil); rec.Code != 403 {
		t.Fatalf("non-admin listed users: %d", rec.Code)
	}
	if rec := w.do("POST", "/api/me/password", map[string]string{"current": "nope", "new": "newwifepass"}); rec.Code != 403 {
		t.Fatalf("wrong current password accepted: %d", rec.Code)
	}
	if rec := w.do("POST", "/api/me/password", map[string]string{"current": "wifepass12", "new": "newwifepass"}); rec.Code != 204 {
		t.Fatalf("change password: %d %s", rec.Code, rec.Body)
	}
	if rec := w.do("GET", "/api/me", nil); rec.Code != 200 {
		t.Fatalf("own password change signed this session out: %d", rec.Code)
	}

	// an admin reset signs the user out everywhere
	if rec := admin.do("PATCH", "/api/admin/users/"+itoa(wife.ID), map[string]any{"password": "resetpass12"}); rec.Code != 204 {
		t.Fatalf("reset: %d", rec.Code)
	}
	if rec := w.do("GET", "/api/me", nil); rec.Code != 401 {
		t.Fatalf("reset didn't end the user's session: %d", rec.Code)
	}

	// guards: last admin, self-delete
	if rec := admin.do("PATCH", "/api/admin/users/"+itoa(me.ID), map[string]any{"is_admin": false}); rec.Code != 409 {
		t.Fatalf("demoted the last admin: %d", rec.Code)
	}
	if rec := admin.do("DELETE", "/api/admin/users/"+itoa(me.ID), nil); rec.Code != 409 {
		t.Fatalf("deleted self: %d", rec.Code)
	}

	// delete cascades to stations
	if _, err := st.CreateStation(context.Background(), store.Station{UserID: wife.ID, Name: "x", Seeds: []string{"a"}, Knobs: store.DefaultKnobs()}); err != nil {
		t.Fatal(err)
	}
	if rec := admin.do("DELETE", "/api/admin/users/"+itoa(wife.ID), nil); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if sts, _ := st.Stations(context.Background(), wife.ID); len(sts) != 0 {
		t.Fatalf("stations survived the delete: %d", len(sts))
	}
	if code := (&client{t: t, h: srv}).login("wife", "resetpass12"); code != 401 {
		t.Fatalf("deleted user can still log in: %d", code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
