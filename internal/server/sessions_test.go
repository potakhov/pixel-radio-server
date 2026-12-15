package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// An app logs in with a device name, gets a bearer token instead of a cookie, and shows up on the account's
// session list, where another session can sign it out.
func TestDeviceSessions(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, _ := auth.HashPassword("adminpass1")
	if _, err := st.CreateUser(context.Background(), "alex", h, false); err != nil {
		t.Fatal(err)
	}
	srv := New(config.Config{}, "test", st, radio.NewEngine(st, nil), nil).Handler()

	web := &client{t: t, h: srv}
	if code := web.login("alex", "adminpass1"); code != 200 || web.cookie == nil {
		t.Fatalf("web login: %d", code)
	}
	app := &client{t: t, h: srv}
	rec := app.do("POST", "/api/login", map[string]string{"name": "alex", "password": "adminpass1", "device": "Alex's iPhone"})
	var body struct{ Token string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != 200 || body.Token == "" || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("device login: %d %s, cookies %d", rec.Code, rec.Body, len(rec.Result().Cookies()))
	}
	bearer := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = "127.0.0.1:1"
		r.Header.Set("Authorization", "Bearer "+body.Token)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}
	if rec := bearer("GET", "/api/me"); rec.Code != 200 {
		t.Fatalf("bearer /api/me: %d", rec.Code)
	}

	var list []store.Session
	rec = web.do("GET", "/api/me/sessions", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 2 {
		t.Fatalf("sessions: %s", rec.Body)
	}
	var device store.Session
	for _, x := range list {
		if x.Device == "Alex's iPhone" {
			device = x
		} else if !x.Current {
			t.Fatalf("the web session should be current: %+v", x)
		}
	}
	if device.ID == "" || device.Current || strings.Contains(rec.Body.String(), body.Token) {
		t.Fatalf("device row: %+v", device)
	}
	if rec := web.do("DELETE", "/api/me/sessions/"+device.ID, nil); rec.Code != 204 {
		t.Fatalf("revoke: %d", rec.Code)
	}
	if rec := bearer("GET", "/api/me"); rec.Code != 401 {
		t.Fatalf("revoked token still works: %d", rec.Code)
	}
	if rec := web.do("DELETE", "/api/me/sessions/"+device.ID, nil); rec.Code != 404 {
		t.Fatalf("second revoke: %d", rec.Code)
	}
	if rec := web.do("GET", "/api/me", nil); rec.Code != 200 {
		t.Fatalf("web session lost: %d", rec.Code)
	}
}
