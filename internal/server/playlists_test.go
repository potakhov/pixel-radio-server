package server

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/library/libtest"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// A playlist from start to finish over the API: fill it with a song, an album and a live artist row, hide a song,
// move a row, freeze the artist, like a song (an account-wide like, never a station's), and keep it private.
func TestPlaylistAPI(t *testing.T) {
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
	var p store.Playlist
	_ = json.Unmarshal(call("POST", "/api/playlists", map[string]string{"name": "  Winter drive "}, 201), &p)
	if p.Name != "Winter drive" {
		t.Fatalf("created %+v", p)
	}
	call("POST", "/api/playlists", map[string]string{"name": " "}, 400)
	base := fmt.Sprintf("/api/playlists/%d", p.ID)

	added := func(body any, wantAdded, wantSkipped int) {
		t.Helper()
		var r map[string]int
		_ = json.Unmarshal(call("POST", base+"/items", body, 200), &r)
		if r["added"] != wantAdded || r["skipped"] != wantSkipped {
			t.Fatalf("add %v: %v, want added %d skipped %d", body, r, wantAdded, wantSkipped)
		}
	}
	added(map[string]any{"tracks": []string{"t10"}}, 1, 0)
	// an add answers with its new rows, so it can be undone
	var undo addResult
	_ = json.Unmarshal(call("POST", base+"/items", map[string]any{"tracks": []string{"t09"}}, 200), &undo)
	if undo.Added != 1 || len(undo.Items) != 1 {
		t.Fatalf("add result %+v", undo)
	}
	call("POST", base+"/items/remove", map[string]any{"items": undo.Items}, 204)
	added(map[string]any{"album": `Tarja\2007 My Winter Storm`}, 3, 0)
	added(map[string]any{"tracks": []string{"t03", "t08"}}, 0, 2) // same recordings as t01, t02
	added(map[string]any{"artist": "tarja", "live": true}, 3, 2)  // t05 t06 t07 new; t01 t02 already in
	added(map[string]any{"artist": "Tarja", "live": true}, 0, 5)  // one live row per artist
	call("POST", base+"/items", map[string]any{"tracks": []string{"nope"}}, 400)

	type out struct {
		store.Playlist
		Artists []struct {
			ID     int64
			Artist string
			Songs  int
		}
		Tracks []struct {
			Item    int64
			TrackID string `json:"track_id"`
			Vote    float32
			Live    bool
		}
	}
	get := func() out {
		t.Helper()
		var o out
		_ = json.Unmarshal(call("GET", base, nil, 200), &o)
		return o
	}
	order := func(o out) string {
		var ids []string
		for _, tr := range o.Tracks {
			ids = append(ids, tr.TrackID)
		}
		return strings.Join(ids, " ")
	}
	o := get()
	if got := order(o); got != "t10 t00 t01 t02 t05 t06 t07" {
		t.Fatalf("order %q", got)
	}
	if len(o.Artists) != 1 || o.Artists[0].Songs != 3 || !o.Tracks[4].Live {
		t.Fatalf("artist row %+v", o.Artists)
	}
	row := o.Artists[0].ID

	// hide the live version from the artist row; move the Nightwish song after the album
	call("DELETE", fmt.Sprintf("%s/items/%d?track=t06", base, row), nil, 204)
	call("POST", fmt.Sprintf("%s/items/%d/move", base, o.Tracks[0].Item), map[string]int64{"after": o.Tracks[3].Item}, 204)
	if got := order(get()); got != "t00 t01 t02 t10 t05 t07" {
		t.Fatalf("after hide and move %q", got)
	}
	// move to the top, then freeze the artist row: same songs, now as their own rows
	call("POST", fmt.Sprintf("%s/items/%d/move", base, o.Tracks[0].Item), map[string]int64{"after": 0}, 204)
	call("POST", fmt.Sprintf("%s/items/%d/freeze", base, row), nil, 200)
	if o = get(); order(o) != "t10 t00 t01 t02 t05 t07" || len(o.Artists) != 0 || o.Tracks[4].Live {
		t.Fatalf("after freeze %q, artists %v", order(o), o.Artists)
	}

	// a 👍 here is an account-wide like
	call("POST", base+"/events", []map[string]string{{"type": "play_start", "track_id": "t01"}, {"type": "up", "track_id": "t01"}}, 204)
	call("POST", base+"/events", []map[string]string{{"type": "down", "track_id": "t01"}}, 400)
	if o = get(); o.Tracks[2].Vote != 1 {
		t.Fatalf("vote not shown: %+v", o.Tracks[2])
	}
	var acct radio.AccountInsight
	_ = json.Unmarshal(call("GET", "/api/account/insight", nil, 200), &acct)
	if len(acct.Liked) != 1 || acct.Liked[0].Track.ID != "t01" || len(acct.Liked[0].Stations) != 0 ||
		len(acct.Liked[0].Playlists) != 1 || acct.Liked[0].Playlists[0] != p.ID {
		t.Fatalf("account likes %+v", acct.Liked)
	}

	// the library's ✓ marks: any release of a recording the playlist plays
	var in map[string][]int64
	_ = json.Unmarshal(call("GET", "/api/playlists/contains?tracks=t03,t09,t07", nil, 200), &in)
	if len(in) != 2 || len(in["t03"]) != 1 || len(in["t07"]) != 1 {
		t.Fatalf("contains %v", in)
	}

	// shuffle, the cursor, and the list
	call("PATCH", base, map[string]any{"shuffle": true}, 200)
	call("PUT", base+"/cursor", store.PlaylistCursor{TrackID: "t02", Pos: 31.5, Seed: 7, At: 3}, 204)
	if o = get(); !o.Shuffle || o.Cursor.TrackID != "t02" || o.Cursor.Seed != 7 {
		t.Fatalf("shuffle/cursor %+v", o.Playlist)
	}
	var list []playlistSummary
	_ = json.Unmarshal(call("GET", "/api/playlists", nil, 200), &list)
	if len(list) != 1 || list[0].Songs != 6 || len(list[0].Covers) != 4 {
		t.Fatalf("list %+v", list)
	}

	// someone else's playlist doesn't exist for you
	other := &client{t: t, h: srv}
	other.login("kate", "password-1")
	if rec := other.do("GET", base, nil); rec.Code != 404 {
		t.Fatalf("kate sees alex's playlist: %d", rec.Code)
	}
	if rec := other.do("POST", base+"/items", map[string]any{"tracks": []string{"t09"}}); rec.Code != 404 {
		t.Fatalf("kate adds to alex's playlist: %d", rec.Code)
	}

	// deleting the playlist keeps its likes in the account (as deleting a station does); an unvoted one stays gone
	call("POST", base+"/events", []map[string]string{{"type": "love", "track_id": "t02"}, {"type": "up", "track_id": "t07"},
		{"type": "unvote", "track_id": "t07"}}, 204)
	call("DELETE", base, nil, 204)
	acct = radio.AccountInsight{}
	_ = json.Unmarshal(call("GET", "/api/account/insight", nil, 200), &acct)
	if len(acct.Liked) != 2 || !acct.Liked[0].Kept || len(acct.Liked[0].Playlists) != 0 {
		t.Fatalf("likes after the playlist went: %+v", acct.Liked)
	}
	loved := false
	for _, l := range acct.Liked {
		loved = loved || l.Track.ID == "t02" && l.Loved
	}
	if !loved {
		t.Fatalf("a 👍👍 kept as a 👍: %+v", acct.Liked)
	}

	// and a station's likes outlive the station
	var sta store.Station
	_ = json.Unmarshal(call("POST", "/api/stations", map[string]any{"name": "S", "seeds": []string{"Tarja"}}, 201), &sta)
	call("POST", fmt.Sprintf("/api/stations/%d/events", sta.ID), []map[string]string{{"type": "up", "track_id": "t09"}}, 204)
	call("DELETE", fmt.Sprintf("/api/stations/%d", sta.ID), nil, 204)
	acct = radio.AccountInsight{}
	_ = json.Unmarshal(call("GET", "/api/account/insight", nil, 200), &acct)
	if len(acct.Liked) != 3 {
		t.Fatalf("likes after the station went: %+v", acct.Liked)
	}
	// the account page removes a kept like
	call("DELETE", "/api/account/kept/t09", nil, 204)
	acct = radio.AccountInsight{}
	_ = json.Unmarshal(call("GET", "/api/account/insight", nil, 200), &acct)
	if len(acct.Liked) != 2 {
		t.Fatalf("a removed kept like stayed: %+v", acct.Liked)
	}
}

// A like is the account's: a playlist shows a song liked on a station (or its other release) as liked, and
// clearing it in the playlist clears it on the station too.
func TestPlaylistShowsAccountLikes(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, _ := auth.HashPassword("password-1")
	if _, err := st.CreateUser(context.Background(), "alex", h, false); err != nil {
		t.Fatal(err)
	}
	eng := radio.NewEngine(st, nil)
	eng.SetLibrary(libtest.Build(t, libtest.Tarja))
	c := &client{t: t, h: New(config.Config{}, "test", st, eng, nil).Handler()}
	c.login("alex", "password-1")
	call := func(method, path string, body any, want int) []byte {
		t.Helper()
		rec := c.do(method, path, body)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}
	var sta store.Station
	_ = json.Unmarshal(call("POST", "/api/stations", map[string]any{"name": "S", "seeds": []string{"Tarja"}}, 201), &sta)
	sbase := fmt.Sprintf("/api/stations/%d", sta.ID)
	call("POST", sbase+"/events", []map[string]string{{"type": "up", "track_id": "t03"}, {"type": "love", "track_id": "t10"}}, 204)
	var p store.Playlist
	_ = json.Unmarshal(call("POST", "/api/playlists", map[string]string{"name": "P"}, 201), &p)
	base := fmt.Sprintf("/api/playlists/%d", p.ID)
	call("POST", base+"/items", map[string]any{"tracks": []string{"t01", "t10", "t09"}}, 200)
	votes := func() map[string]float32 {
		var o struct {
			Tracks []struct {
				TrackID string `json:"track_id"`
				Vote    float32
			}
		}
		_ = json.Unmarshal(call("GET", base, nil, 200), &o)
		out := map[string]float32{}
		for _, tr := range o.Tracks {
			out[tr.TrackID] = tr.Vote
		}
		return out
	}
	// t01 is the album copy of the single's t03, liked on the station; t10 is loved there
	if v := votes(); v["t01"] != 1 || v["t10"] != 2 || v["t09"] != 0 {
		t.Fatalf("votes %v", v)
	}
	call("POST", base+"/events", []map[string]string{{"type": "unvote", "track_id": "t01"}}, 204)
	if v := votes(); v["t01"] != 0 || v["t10"] != 2 {
		t.Fatalf("after clearing in the playlist: %v", v)
	}
	var acct radio.AccountInsight
	_ = json.Unmarshal(call("GET", "/api/account/insight", nil, 200), &acct)
	if len(acct.Liked) != 1 || acct.Liked[0].Track.ID != "t10" {
		t.Fatalf("the station's like of t03 should be gone: %+v", acct.Liked)
	}
}
