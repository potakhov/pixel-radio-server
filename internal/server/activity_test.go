package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/library/libtest"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

func TestActivityAndLibraryGenres(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, _ := auth.HashPassword("botpass1234")
	if _, err := st.CreateUser(ctx, "bot", h, false); err != nil {
		t.Fatal(err)
	}
	eng := radio.NewEngine(st, nil)
	handler := New(config.Config{WorkerToken: "wt"}, "test", st, eng, nil).Handler()
	c := &client{t: t, h: handler}

	post := func(body, from string) int {
		req := httptest.NewRequest("POST", "/internal/activity", bytes.NewBufferString(body))
		req.RemoteAddr = from
		req.Header.Set("Authorization", "Bearer wt")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post(`{"kind":"analysis_done","data":{"added":3}}`, "203.0.113.9:1"); code != 403 {
		t.Fatalf("from outside the LAN: %d", code)
	}
	for _, bad := range []string{`{"kind":"Bad Kind"}`, `{"kind":"x","data":[1]}`, `{"kind":"x","data":"s"}`} {
		if code := post(bad, "127.0.0.1:1"); code != 400 {
			t.Fatalf("%s: %d", bad, code)
		}
	}
	for _, ok := range []string{`{"kind":"analysis_started","data":{"tracks":3,"albums":["Tarja\\2007 My Winter Storm"]}}`,
		`{"kind":"analysis_done","data":{"added":3,"updated":0,"removed":0,"errors":0,"library":11}}`, `{"kind":"graph_recovered"}`} {
		if code := post(ok, "127.0.0.1:1"); code != 200 {
			t.Fatalf("%s: %d", ok, code)
		}
	}

	if rec := c.do("GET", "/api/activity", nil); rec.Code != 401 {
		t.Fatalf("signed out: %d", rec.Code)
	}
	if code := c.login("bot", "botpass1234"); code != 200 {
		t.Fatalf("login: %d", code)
	}
	var got struct{ Events []store.Activity }
	list := func(q string) string {
		got.Events = nil
		rec := c.do("GET", "/api/activity"+q, nil)
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatalf("activity%s: %d %s", q, rec.Code, rec.Body)
		}
		var s []string
		for _, e := range got.Events {
			s = append(s, fmt.Sprintf("%d:%s:%s", e.ID, e.Kind, e.Data))
		}
		return fmt.Sprint(s)
	}
	if s := list(""); s != `[1:analysis_started:{"tracks":3,"albums":["Tarja\\2007 My Winter Storm"]} 2:analysis_done:{"added":3,"updated":0,"removed":0,"errors":0,"library":11} 3:graph_recovered:{}]` {
		t.Fatalf("newest: %s", s)
	}
	if s := list("?limit=2"); s != `[2:analysis_done:{"added":3,"updated":0,"removed":0,"errors":0,"library":11} 3:graph_recovered:{}]` {
		t.Fatalf("newest two: %s", s)
	}
	if s := list("?after=2"); s != `[3:graph_recovered:{}]` {
		t.Fatalf("after 2: %s", s)
	}
	if s := list("?after=3"); s != `[]` {
		t.Fatalf("after 3: %s", s)
	}
	if rec := c.do("GET", "/api/activity?after=x", nil); rec.Code != 400 {
		t.Fatalf("bad after: %d", rec.Code)
	}

	// the library document names each album's genre tags
	lib := libtest.Build(t, libtest.Tarja)
	for i := range lib.Tracks {
		switch lib.Tracks[i].Artist {
		case "Tarja":
			lib.Tracks[i].Genres = "Symphonic Metal; Classical"
		case "Nightwish":
			lib.Tracks[i].Genres = "Symphonic Metal"
		}
	}
	eng.SetLibrary(lib)
	var doc libraryDoc
	_ = json.Unmarshal(c.do("GET", "/api/library", nil).Body.Bytes(), &doc)
	if fmt.Sprint(doc.Genres) != "[Classical Symphonic Metal]" {
		t.Fatalf("genres %v", doc.Genres)
	}
	byName := map[string]string{}
	for _, al := range doc.Albums {
		byName[al.Name] = fmt.Sprint(al.Genres)
	}
	if byName["My Winter Storm"] != "[0 1]" || byName["Once"] != "[1]" {
		t.Fatalf("album genres %v", byName)
	}
}
