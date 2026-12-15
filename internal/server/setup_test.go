package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

func TestFirstRunSetup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := New(config.Config{}, "test", st, radio.NewEngine(st, nil), nil)
	code, err := srv.PrepareSetup(ctx)
	if err != nil || len(code) != 9 {
		t.Fatalf("code %q err %v", code, err)
	}
	c := &client{t: t, h: srv.Handler()}
	needed := func() bool {
		var out struct{ Needed bool }
		rec := c.do("GET", "/api/setup", nil)
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Needed
	}
	if !needed() {
		t.Fatal("a server without accounts needs setup")
	}
	if rec := c.do("POST", "/api/setup", map[string]string{"code": "AAAA-AAAA", "name": "alex", "password": "longenough1"}); rec.Code != 403 {
		t.Fatalf("wrong code: %d", rec.Code)
	}
	// the code is typed loosely: lower case, no dash
	loose := strings.ToLower(strings.ReplaceAll(code, "-", ""))
	rec := c.do("POST", "/api/setup", map[string]string{"code": loose, "name": "alex", "password": "longenough1"})
	if rec.Code != 200 {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body)
	}
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == sessionCookie {
			c.cookie = ck
			if ck.Secure {
				t.Fatal("plain http: the cookie must not be Secure, or the browser drops it")
			}
		}
	}
	if rec := c.do("GET", "/api/me", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"is_admin":true`) {
		t.Fatalf("me after setup: %d %s", rec.Code, rec.Body)
	}
	if needed() {
		t.Fatal("setup still offered")
	}
	if rec := c.do("POST", "/api/setup", map[string]string{"code": code, "name": "eve", "password": "longenough1"}); rec.Code != 409 {
		t.Fatalf("second setup: %d", rec.Code)
	}
	// a server that starts with accounts offers no setup at all
	if code, _ := New(config.Config{}, "test", st, nil, nil).PrepareSetup(ctx); code != "" {
		t.Fatalf("code with accounts: %q", code)
	}
}

func TestScanRequests(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for name, admin := range map[string]bool{"alex": true, "kid": false} {
		h, _ := auth.HashPassword("longenough1")
		if _, err := st.CreateUser(ctx, name, h, admin); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(config.Config{WorkerToken: "wt", ScanToken: "st"}, "test", st, radio.NewEngine(st, nil), nil)
	handler := srv.Handler()
	wait := func(query string) (seq int64, epoch string) {
		req := httptest.NewRequest("GET", "/internal/scan?"+query, nil)
		req.RemoteAddr = "127.0.0.1:1"
		req.Header.Set("Authorization", "Bearer wt")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out struct {
			Seq   int64
			Epoch string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("wait: %d %s", rec.Code, rec.Body)
		}
		return out.Seq, out.Epoch
	}
	seq, epoch := wait("") // the analyzer's first call: answered at once
	if seq != 0 || epoch == "" {
		t.Fatalf("first wait: %d %q", seq, epoch)
	}
	webhook := func(auth string) int {
		req := httptest.NewRequest("POST", "/api/scan", nil)
		req.RemoteAddr = "203.0.113.5:1" // the webhook works from anywhere: the token is the guard
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := webhook(""); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code := webhook("Bearer nope"); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	// the analyzer is waiting when the webhook comes
	got := make(chan int64)
	go func() { s, _ := wait("after=0&epoch=" + epoch); got <- s }()
	time.Sleep(50 * time.Millisecond)
	if code := webhook("Bearer st"); code != 202 {
		t.Fatalf("webhook: %d", code)
	}
	select {
	case s := <-got:
		if s != 1 {
			t.Fatalf("seq after the webhook: %d", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting analyzer wasn't woken")
	}
	// admins ask from the web; other accounts can't
	c := &client{t: t, h: handler}
	c.login("kid", "longenough1")
	if rec := c.do("POST", "/api/scan", nil); rec.Code != 401 {
		t.Fatalf("non-admin: %d", rec.Code)
	}
	c.login("alex", "longenough1")
	if rec := c.do("POST", "/api/scan", nil); rec.Code != 202 {
		t.Fatalf("admin: %d", rec.Code)
	}
	// a restarted server (another epoch) answers at once, whatever the count
	if s, e := wait("after=5&epoch=old"); s != 2 || e != epoch {
		t.Fatalf("other epoch: %d %q", s, e)
	}
}
