package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/library/libtest"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

func writeImage(t *testing.T, path string, w, h int, asPNG bool) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, x%h, color.RGBA{200, 80, 20, 255})
	}
	var b bytes.Buffer
	if asPNG {
		_ = png.Encode(&b, img)
	} else {
		_ = jpeg.Encode(&b, img, nil)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Artist art comes from the artist folder, covers from the album folder; ?w= serves a cached thumbnail (snapped to
// a fixed width, a PNG kept a PNG), and art that is missing is a 404. Biographies come from the analyzer.
func TestArtistArtAndInfo(t *testing.T) {
	music, data := t.TempDir(), t.TempDir()
	writeImage(t, filepath.Join(music, "Tarja", "folder.jpg"), 800, 600, false)
	writeImage(t, filepath.Join(music, "Tarja", "logo.png"), 1000, 200, true)
	writeImage(t, filepath.Join(music, "Tarja", "2007 My Winter Storm", "cover.jpg"), 500, 500, false)

	st, err := store.Open(filepath.Join(data, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, _ := auth.HashPassword("password-1")
	if _, err := st.CreateUser(context.Background(), "alex", h, false); err != nil {
		t.Fatal(err)
	}
	eng := radio.NewEngine(st, nil)
	lib := libtest.Build(t, libtest.Tarja)
	// similar artists: one in the library, five outside it ("nightwish" is ours, whatever the graph says)
	if err := lib.AttachGraph([]byte(`{"version":1,"built_at":"now","edges":[
		{"from":"Tarja","to":"Nightwish","in_library":true,"w":0.9},
		{"from":"Tarja","to":"Xandria","in_library":false,"w":0.5},
		{"from":"Tarja","to":"Epica","in_library":false,"w":0.8},
		{"from":"Tarja","to":"nightwish","in_library":false,"w":0.7},
		{"from":"Tarja","to":"ReVamp","in_library":false,"w":0.4},
		{"from":"Tarja","to":"Delain","in_library":false,"w":0.3},
		{"from":"Tarja","to":"Within Temptation","in_library":false,"w":0.2}]}`)); err != nil {
		t.Fatal(err)
	}
	eng.SetLibrary(lib)
	srv := New(config.Config{MusicRoot: music, DataDir: data, WorkerToken: "wt"}, "test", st, eng, nil)
	c := &client{t: t, h: srv.Handler()}
	c.login("alex", "password-1")

	size := func(path string) (string, image.Point) {
		t.Helper()
		rec := c.do("GET", path, nil)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		cfg, format, err := image.DecodeConfig(rec.Body)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return format, image.Pt(cfg.Width, cfg.Height)
	}
	if f, p := size("/api/artists/tarja/art/photo"); f != "jpeg" || p != image.Pt(800, 600) {
		t.Fatalf("photo: %s %v", f, p)
	}
	if f, p := size("/api/artists/Tarja/art/photo?w=200"); f != "jpeg" || p != image.Pt(320, 240) {
		t.Fatalf("photo thumbnail: %s %v", f, p)
	}
	if f, p := size("/api/artists/Tarja/art/logo?w=100"); f != "png" || p != image.Pt(160, 32) {
		t.Fatalf("logo thumbnail: %s %v", f, p)
	}
	if f, p := size("/api/tracks/t01/cover?w=640"); f != "jpeg" || p != image.Pt(500, 500) {
		t.Fatalf("a cover smaller than the thumbnail is served as it is: %s %v", f, p)
	}
	if f, p := size("/api/tracks/t01/cover?w=300"); f != "jpeg" || p.X != 320 {
		t.Fatalf("cover thumbnail: %s %v", f, p)
	}
	thumbs, _ := filepath.Glob(filepath.Join(data, "thumbs", "*", "*"))
	if len(thumbs) != 3 {
		t.Fatalf("thumbnails cached: %v", thumbs)
	}
	for _, p := range []string{"/api/artists/Tarja/art/backdrop", "/api/artists/Nobody/art/photo", "/api/artists/Tarja/art/x"} {
		if rec := c.do("GET", p, nil); rec.Code != 404 {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}

	// biographies: pushed by the analyzer (LAN, worker token), looked up case-insensitively
	push := func(doc string) *http.Request {
		t.Helper()
		req := httptest.NewRequest("POST", "/internal/artists", bytes.NewBufferString(doc))
		req.RemoteAddr = "127.0.0.1:1"
		req.Header.Set("Authorization", "Bearer wt")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("import: %d %s", rec.Code, rec.Body)
		}
		return req
	}
	// a document from before per-artist sources: its bios are the document's (Last.fm)
	req := push(`{"version":1,"source":"last.fm","artists":{"Tarja":{"bio":"Old.","tags":["symphonic metal"],"url":"u","listeners":5}}}`)
	if inf, ok := srv.artistInfo(req, "TARJA"); !ok || inf.Source != "last.fm" {
		t.Fatalf("old document: %+v %v", inf, ok)
	}
	req = push(`{"version":1,"source":"wikipedia","artists":{"Tarja":{"bio":"A Finnish singer.","tags":["symphonic metal"],"url":"u","source":"wikipedia"},` +
		`"Nobody Known":{"bio":"","tags":[],"url":"","source":""}}}`)
	inf, ok := srv.artistInfo(req, "TARJA")
	if !ok || inf.Bio != "A Finnish singer." || inf.Tags[0] != "symphonic metal" || inf.Source != "wikipedia" {
		t.Fatalf("info %+v %v", inf, ok)
	}
	if inf, _ := srv.artistInfo(req, "Nobody Known"); inf.Source != "" {
		t.Fatalf("no bio, no source: %+v", inf)
	}

	// the artist page: bio, which art there is, the stations seeded with the artist
	if _, err := st.CreateStation(context.Background(), store.Station{UserID: 1, Name: "Symphonic", Seeds: []string{"tarja"},
		Knobs: store.DefaultKnobs()}); err != nil {
		t.Fatal(err)
	}
	var page artistPageOut
	rec := c.do("GET", "/api/artists/tarja", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &page)
	if rec.Code != 200 || page.Name != "Tarja" || page.Bio != "A Finnish singer." || page.BioSource != "wikipedia" || fmt.Sprint(page.Art) != "[photo logo]" ||
		len(page.Stations) != 1 || page.Stations[0].Name != "Symphonic" {
		t.Fatalf("artist page %d %+v", rec.Code, page)
	}
	// ours first (linked), then the three strongest we don't have (shown unlinked)
	var sim []string
	for _, s := range page.Similar {
		sim = append(sim, fmt.Sprintf("%s:%v", s.Name, s.InLibrary))
	}
	if fmt.Sprint(sim) != "[Nightwish:true Epica:false Xandria:false ReVamp:false]" {
		t.Fatalf("similar %v", sim)
	}
	if n := len(lib.Graph.Outside[0]) + len(lib.Graph.Outside[1]); n != 5 {
		t.Fatalf("outside edges kept: %d, want 5 (all of them, without the library's own Nightwish)", n)
	}

	// the library document: artists with releases, albums by folder (a disc folder is its album), every song
	var doc2 libraryDoc
	rec = c.do("GET", "/api/library", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &doc2)
	if rec.Code != 200 || len(doc2.Artists) != 2 || len(doc2.Albums) != 5 || len(doc2.Songs) != 11 {
		t.Fatalf("library: %d, %d artists, %d albums, %d songs", rec.Code, len(doc2.Artists), len(doc2.Albums), len(doc2.Songs))
	}
	types := map[string]string{}
	for _, al := range doc2.Albums {
		types[al.Name] = al.Type
	}
	if types["I Walk Alone (Single)"] != "single" || types["Act I (Live)"] != "live" || types["My Winter Storm"] != "album" {
		t.Fatalf("release types %v", types)
	}
	etag := rec.Header().Get("ETag")
	r2 := httptest.NewRequest("GET", "/api/library", nil)
	r2.RemoteAddr = "127.0.0.1:1"
	r2.AddCookie(c.cookie)
	r2.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, r2)
	if rec.Code != 304 {
		t.Fatalf("repeat library fetch: %d", rec.Code)
	}
}
