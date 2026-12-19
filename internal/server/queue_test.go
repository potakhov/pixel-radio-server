package server

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/library/libtest"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// The queue: play an album, put songs next and last, move a song already in it, save it as a
// playlist, empty it; it stays out of the playlist list and can't be deleted.
func TestQueueAPI(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, u := range []string{"alex", "kate"} {
		h, _ := auth.HashPassword("password-1")
		if _, err := st.CreateUser(context.Background(), u, h, false); err != nil {
			t.Fatal(err)
		}
	}
	eng := radio.NewEngine(st, nil)
	eng.SetLibrary(libtest.Build(t, libtest.Tarja))
	srv := New(config.Config{}, "test", st, eng, nil).Handler()
	c := &client{t: t, h: srv}
	if code := c.login("alex", "password-1"); code != 200 {
		t.Fatalf("login %d", code)
	}
	call := func(method, path string, body any, want int) []byte {
		t.Helper()
		rec := c.do(method, path, body)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s (want %d)", method, path, rec.Code, rec.Body, want)
		}
		return rec.Body.Bytes()
	}
	type queueOut struct {
		store.Playlist
		Tracks []struct {
			Item    int64  `json:"item"`
			TrackID string `json:"track_id"`
		} `json:"tracks"`
	}
	get := func(body []byte) queueOut {
		t.Helper()
		var q queueOut
		if err := json.Unmarshal(body, &q); err != nil {
			t.Fatal(err)
		}
		return q
	}
	ids := func(q queueOut) []string {
		var out []string
		for _, tr := range q.Tracks {
			out = append(out, tr.TrackID)
		}
		return out
	}

	q := get(call("GET", "/api/queue", nil, 200))
	if q.Kind != "queue" || q.Name != store.QueueName || len(q.Tracks) != 0 {
		t.Fatalf("new queue %+v", q)
	}
	// Play an album from its second song: every track, intro included, in order; the cursor on that song
	q = get(call("PUT", "/api/queue", map[string]any{"album": `Tarja\2007 My Winter Storm`, "start": "t01"}, 200))
	if got := ids(q); !slices.Equal(got, []string{"t00", "t01", "t02"}) || q.Name != "My Winter Storm" || q.Shuffle || q.Cursor.TrackID != "t01" {
		t.Fatalf("played album: %v %+v", got, q.Playlist)
	}
	again := get(call("GET", "/api/queue", nil, 200))
	if again.ID != q.ID || again.Cursor.TrackID != "t01" {
		t.Fatalf("queue again %+v", again.Playlist)
	}
	playing := q.Tracks[1].Item // t01

	// Play next: right after the song playing; Add to queue: at the end
	call("POST", "/api/queue/items", map[string]any{"tracks": []string{"t09"}, "next": true, "after": playing}, 200)
	call("POST", "/api/queue/items", map[string]any{"tracks": []string{"t10"}}, 200)
	if got := ids(get(call("GET", "/api/queue", nil, 200))); !slices.Equal(got, []string{"t00", "t01", "t09", "t02", "t10"}) {
		t.Fatalf("after adds: %v", got)
	}
	// a song already queued moves (the same recording from another release counts); the one playing stays put
	var r addResult
	_ = json.Unmarshal(call("POST", "/api/queue/items", map[string]any{"tracks": []string{"t10", "t03"}, "next": true, "after": playing}, 200), &r)
	if got := ids(get(call("GET", "/api/queue", nil, 200))); !slices.Equal(got, []string{"t00", "t01", "t10", "t09", "t02"}) || r.Added != 1 {
		t.Fatalf("after moving: %v (%+v)", got, r)
	}
	// Play next with nothing playing goes first
	call("POST", "/api/queue/items", map[string]any{"tracks": []string{"t05"}, "next": true}, 200)
	if got := ids(get(call("GET", "/api/queue", nil, 200))); got[0] != "t05" {
		t.Fatalf("next with nothing playing: %v", got)
	}

	// it is no playlist: not listed, not deletable, but its own calls work (shuffle, cursor, events)
	var list []playlistSummary
	_ = json.Unmarshal(call("GET", "/api/playlists", nil, 200), &list)
	if len(list) != 0 {
		t.Fatalf("queue listed as a playlist: %+v", list)
	}
	base := fmt.Sprintf("/api/playlists/%d", q.ID)
	call("DELETE", base, nil, 400)
	call("PATCH", base, map[string]any{"shuffle": true}, 200)
	call("PUT", base+"/cursor", map[string]any{"track_id": "t09", "pos": 12}, 204)
	call("POST", base+"/events", []map[string]string{{"type": "up", "track_id": "t09"}}, 204)

	// Save as playlist
	var p store.Playlist
	_ = json.Unmarshal(call("POST", "/api/queue/save", map[string]string{"name": "Evening"}, 201), &p)
	var saved queueOut
	saved = get(call("GET", fmt.Sprintf("/api/playlists/%d", p.ID), nil, 200))
	if got := ids(saved); len(got) != 6 || got[0] != "t05" || saved.Kind != "" {
		t.Fatalf("saved playlist: %v %+v", got, saved.Playlist)
	}

	// Shuffle an artist: the artist's songs, shuffle on
	q = get(call("PUT", "/api/queue", map[string]any{"artist": "nightwish", "shuffle": true}, 200))
	if got := ids(q); len(got) != 2 || !q.Shuffle || q.Name != "Nightwish" || q.Cursor.TrackID != "" {
		t.Fatalf("shuffled artist: %v %+v", got, q.Playlist)
	}
	call("PUT", "/api/queue", map[string]any{"album": "Nobody\\1999 Nothing"}, 404)
	call("PUT", "/api/queue", map[string]any{}, 400)

	// emptied at its end
	call("DELETE", "/api/queue", nil, 204)
	q = get(call("GET", "/api/queue", nil, 200))
	if len(q.Tracks) != 0 || q.Name != store.QueueName || q.Shuffle {
		t.Fatalf("emptied queue %+v %v", q.Playlist, ids(q))
	}
	call("POST", "/api/queue/save", map[string]string{"name": "Empty"}, 400)
	// adding to an empty queue names it
	call("POST", "/api/queue/items", map[string]any{"album": `Tarja\2012 Act I (Live)`}, 200)
	if q = get(call("GET", "/api/queue", nil, 200)); q.Name != "Act I (Live)" || len(q.Tracks) != 2 {
		t.Fatalf("filled queue %+v %v", q.Playlist, ids(q))
	}

	// each account has its own
	c2 := &client{t: t, h: srv}
	if code := c2.login("kate", "password-1"); code != 200 {
		t.Fatalf("login %d", code)
	}
	rec := c2.do("GET", "/api/queue", nil)
	var kq queueOut
	_ = json.Unmarshal(rec.Body.Bytes(), &kq)
	if rec.Code != 200 || kq.ID == q.ID || len(kq.Tracks) != 0 {
		t.Fatalf("kate's queue %d %+v", rec.Code, kq.Playlist)
	}
	if rec := c2.do("GET", base, nil); rec.Code != 404 {
		t.Fatalf("kate reads alex's queue: %d", rec.Code)
	}
}
