package server

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/library/libtest"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

func TestStatsAndHiddenSuggestions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, _ := auth.HashPassword("alexpass12")
	if _, err := st.CreateUser(ctx, "alex", h, false); err != nil {
		t.Fatal(err)
	}
	eng := radio.NewEngine(st, nil)
	c := &client{t: t, h: New(config.Config{}, "test", st, eng, nil).Handler()}
	if code := c.login("alex", "alexpass12"); code != 200 {
		t.Fatalf("login: %d", code)
	}
	if rec := c.do("GET", "/api/me/stats", nil); rec.Code != 503 {
		t.Fatalf("no library yet: %d", rec.Code)
	}
	eng.SetLibrary(libtest.Build(t, libtest.Tarja))

	var s radio.Stats
	rec := c.do("GET", "/api/me/stats", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil || rec.Code != 200 {
		t.Fatalf("stats: %d %s", rec.Code, rec.Body)
	}
	if s.Week.Days != 7 || s.Month.Days != 30 || s.Suggestions == nil || s.GraphReady {
		t.Fatalf("empty stats: %+v", s)
	}
	if rec := c.do("POST", "/api/me/hidden-suggestions", map[string]string{"name": " "}); rec.Code != 400 {
		t.Fatalf("blank name: %d", rec.Code)
	}
	if rec := c.do("POST", "/api/me/hidden-suggestions", map[string]string{"name": "Epica", "mbid": "m"}); rec.Code != 204 {
		t.Fatalf("hide: %d %s", rec.Code, rec.Body)
	}
	_ = json.Unmarshal(c.do("GET", "/api/me/stats", nil).Body.Bytes(), &s)
	if len(s.Hidden) != 1 || s.Hidden[0].Name != "Epica" {
		t.Fatalf("hidden: %+v", s.Hidden)
	}
	if rec := c.do("DELETE", "/api/me/hidden-suggestions", map[string]string{"name": "Epica"}); rec.Code != 204 {
		t.Fatalf("unhide: %d", rec.Code)
	}
	_ = json.Unmarshal(c.do("GET", "/api/me/stats", nil).Body.Bytes(), &s)
	if len(s.Hidden) != 0 {
		t.Fatalf("still hidden: %+v", s.Hidden)
	}
	var me map[string]any
	_ = json.Unmarshal(c.do("GET", "/api/me", nil).Body.Bytes(), &me)
	if _, ok := me["digest_telegram"]; ok || me["name"] != "alex" {
		t.Fatalf("me: %v", me)
	}
}
