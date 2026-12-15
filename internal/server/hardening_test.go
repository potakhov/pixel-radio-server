package server

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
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

func hardeningServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h, _ := auth.HashPassword("adminpass1")
	if _, err := st.CreateUser(context.Background(), "alex", h, true); err != nil {
		t.Fatal(err)
	}
	return New(config.Config{}, "test", st, radio.NewEngine(st, nil), nil), st
}

// Signing in doesn't use up the account's attempts; wrong passwords do, and then even the right one waits.
func TestNameLimitCountsWrongPasswordsOnly(t *testing.T) {
	s, _ := hardeningServer(t)
	s.logins = auth.NewLimiter(1000, time.Minute) // the per-address limit isn't what's tested here
	c := &client{t: t, h: s.Handler()}
	for i := 0; i < 30; i++ {
		if code := c.login("alex", "adminpass1"); code != 200 {
			t.Fatalf("sign-in %d: %d", i+1, code)
		}
	}
	for i := 0; i < 20; i++ {
		if code := c.login("Alex", "wrong-password"); code != 401 {
			t.Fatalf("wrong password %d: %d", i+1, code)
		}
	}
	if code := c.login("alex", "adminpass1"); code != 429 {
		t.Fatalf("right password after 20 wrong ones: %d, want 429", code)
	}
	// an unknown name is refused the same way, and counts against that name
	if code := c.login("nobody", "whatever1"); code != 401 {
		t.Fatalf("unknown name: %d", code)
	}
}

// A client that sends headers and then trickles its body is cut off, not waited for.
func TestSlowBodyIsCutOff(t *testing.T) {
	s, _ := hardeningServer(t)
	old := bodyTimeout
	bodyTimeout = 300 * time.Millisecond
	defer func() { bodyTimeout = old }()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /api/login HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"name\":")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer to a stalled body: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 || time.Since(start) > 3*time.Second {
		t.Fatalf("stalled body: %d after %v", resp.StatusCode, time.Since(start))
	}
}
