package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/config"
)

func TestHealthz(t *testing.T) {
	root := t.TempDir()
	srv := New(config.Config{MusicRoot: root}, "test", nil, nil, nil)

	get := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	if b := get(); b["music"] != false || b["version"] != "test" {
		t.Fatalf("empty music folder (not mounted): %v", b)
	}

	if err := os.MkdirAll(filepath.Join(root, "Some Artist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if b := get(); b["music"] != true {
		t.Fatalf("with music: %v", b)
	}
}
