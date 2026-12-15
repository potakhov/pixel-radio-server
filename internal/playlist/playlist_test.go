package playlist

import (
	"fmt"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/library/libtest"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

func ids(lib *library.Library, es []Entry) []string {
	var out []string
	for _, e := range es {
		if e.Track < 0 {
			out = append(out, "-")
		} else {
			out = append(out, lib.Tracks[e.Track].ID)
		}
	}
	return out
}

func eq(a, b []string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

// A whole artist: every recording once, its best copy, in discography order; no intro, no single copy of an album
// song, no radio edit of one; a song found only on a single, and live recordings, stay.
func TestArtistSongs(t *testing.T) {
	lib := libtest.Build(t, libtest.Tarja)
	a, _ := lib.ArtistIndex("tarja")
	var got []string
	for _, i := range ArtistSongs(lib, a) {
		got = append(got, lib.Tracks[i].ID)
	}
	if want := []string{"t05", "t01", "t02", "t06", "t07"}; !eq(got, want) {
		t.Fatalf("artist songs %v, want %v", got, want)
	}
}

// An album brings every track, intro included, in disc and track order; a disc folder belongs to its album.
func TestAlbumTracks(t *testing.T) {
	lib := libtest.Build(t, libtest.Tarja)
	var got []string
	for _, i := range AlbumTracks(lib, `Tarja\2012 Act I (Live)`) {
		got = append(got, lib.Tracks[i].ID)
	}
	if want := []string{"t06", "t07"}; !eq(got, want) {
		t.Fatalf("album %v, want %v", got, want)
	}
	if got := AlbumTracks(lib, `tarja\2007 my winter storm`); len(got) != 3 || lib.Tracks[got[0]].ID != "t00" {
		t.Fatalf("album by folder, case-insensitively: %v", got)
	}
}

// Rows expand in order; a recording plays once even when two rows bring it (a live artist row and a single track
// row of the same song); hidden songs stay out of a live row.
func TestExpand(t *testing.T) {
	lib := libtest.Build(t, libtest.Tarja)
	items := []store.PlaylistItem{
		{ID: 1, Kind: "track", Ref: "t10"},
		{ID: 2, Kind: "track", Ref: "t08"}, // the compilation copy of Boy and the Ghost
		{ID: 3, Kind: "artist", Ref: "Tarja"},
		{ID: 4, Kind: "track", Ref: "t09"},
	}
	got := Expand(lib, items, map[int64][]string{3: {"t06"}})
	if want := []string{"t10", "t08", "t05", "t01", "t07", "t09"}; !eq(ids(lib, got), want) {
		t.Fatalf("expanded %v, want %v", ids(lib, got), want)
	}
	if !got[2].Live || got[0].Live || got[2].Item != 3 || got[5].Live {
		t.Fatalf("entry flags: %+v", got)
	}
}

// A track row whose track is gone (its release was replaced) plays the same song from another release: the same
// album name first, then the closest length; never a different recording of it. Nothing at all: a gap (-1).
func TestReplaced(t *testing.T) {
	lib := libtest.Build(t, libtest.Tarja)
	gone := func(title, album string, dur float64) store.PlaylistItem {
		return store.PlaylistItem{ID: 9, Kind: "track", Ref: "gone-id", Artist: "Tarja", Title: title, Album: album, Duration: dur}
	}
	cases := []struct {
		it   store.PlaylistItem
		want string
	}{
		{gone("I Walk Alone", "I Walk Alone (Single)", 236), "t03"}, // its own album still has a copy
		{gone("I Walk Alone", "My Winter Storm (Deluxe)", 237), "t01"},
		{gone("Boy and the Ghost", "Something Else", 262), "t02"}, // the studio album over the compilation
		{gone("I Walk Alone (Live)", "Act I (Live)", 290), "t06"},
		{gone("Boy and the Ghost", "Act I (Live)", 330), "-"}, // 30 s off: another recording, not a replacement
		{gone("No Such Song", "x", 200), "-"},
	}
	for _, c := range cases {
		got := ids(lib, Expand(lib, []store.PlaylistItem{c.it}, nil))
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s / %s: got %v, want %s", c.it.Title, c.it.Album, got, c.want)
		}
	}
	if e := Expand(lib, []store.PlaylistItem{gone("I Walk Alone", "My Winter Storm", 236)}, nil); !e[0].Replaced {
		t.Fatal("a resolved row isn't marked replaced")
	}
}

// Adding skips what the playlist already plays (any row, any release of the same recording) and repeats in the batch.
func TestNew(t *testing.T) {
	lib := libtest.Build(t, libtest.Tarja)
	have := Expand(lib, []store.PlaylistItem{{ID: 1, Kind: "track", Ref: "t01"}}, nil)
	add := []int{lib.ByID["t03"], lib.ByID["t02"], lib.ByID["t08"], lib.ByID["t04"]}
	rows, skipped := New(lib, have, add)
	var got []string
	for _, r := range rows {
		got = append(got, r.Ref)
	}
	if !eq(got, []string{"t02", "t04"}) || skipped != 2 {
		t.Fatalf("added %v (skipped %d), want [t02 t04] (skipped 2)", got, skipped)
	}
	if rows[0].Title != "Boy and the Ghost" || rows[0].Album != "My Winter Storm" || rows[0].Duration != 262 {
		t.Fatalf("a row doesn't record its song: %+v", rows[0])
	}
}
