package catalog

import (
	"strings"
	"testing"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/library"
)

func TestBuild(t *testing.T) {
	tr := func(artist, albumPath, folder, year, name, kind, disc, no, title string, size int64, genres, mtime string) library.Track {
		return library.Track{Artist: artist, AlbumPath: albumPath, Folder: folder, Year: year, Album: name, Kind: kind,
			Disc: disc, TrackNo: no, Title: title, Size: size, Genres: genres, Mtime: mtime}
	}
	lib := &library.Library{Tracks: []library.Track{
		tr("Motörhead", "Motörhead/1980 Ace of Spades", "Motörhead/1980 Ace of Spades", "1980", "Ace of Spades", "Album", "", "2", "Love Me Like a Reptile", 2<<20, "Heavy Metal;Rock", "2026-05-01T10:00:00Z"),
		tr("Motörhead", "Motörhead/1980 Ace of Spades", "Motörhead/1980 Ace of Spades", "1980", "Ace of Spades", "Album", "", "1", "Ace of Spades", 1<<20, "heavy metal", "2026-05-03T10:00:00Z"),
		tr("Before The Dawn", "Before The Dawn/2015 My Darkness (Split)", "Before The Dawn/2015 My Darkness (Split)", "2015", "My Darkness (Split)", "Compilation", "2", "1", "B", 1<<20, "Gothic Metal", "2026-05-02T10:00:00Z"),
		tr("Before The Dawn", "Before The Dawn/2015 My Darkness (Split)", "Before The Dawn/2015 My Darkness (Split)", "2015", "My Darkness (Split)", "Compilation", "1", "1", "A", 1<<20, "Gothic Metal", "2026-05-02T10:00:00Z"),
		tr("Katatonia", "Katatonia/2001 Last Fair Deal/2011 Last Fair Deal Gone Down (Remastered)", "Katatonia/2001 Last Fair Deal", "2011", "Last Fair Deal Gone Down (Remastered)", "", "", "1", "Dispossession", 1<<20, "Doom Metal;Rock", "2026-05-04T10:00:00Z"),
	}}
	d := Build(lib, time.Date(2026, 11, 6, 21, 0, 0, 0, time.UTC))

	if d.Totals.Albums != 3 || d.Totals.Tracks != 5 || d.Totals.Artists != 3 || d.Generated != "2026-11-06 21:00" {
		t.Fatalf("totals %+v generated %q", d.Totals, d.Generated)
	}
	ace := d.Albums[0]
	if ace.P != `Motörhead/1980 Ace of Spades` || ace.T != 2 || ace.MB != 3 || ace.M != "2026-05-03" || ace.Y == nil || *ace.Y != 1980 ||
		strings.Join(ace.TR, "|") != "Ace of Spades|Love Me Like a Reptile" || d.Artists[ace.A].N != "Motörhead" {
		t.Fatalf("ace %+v", ace)
	}
	// "Heavy Metal" and "heavy metal" are one genre (first spelling), weighted by tracks
	if g := d.Genres[ace.G[0]]; g.N != "Heavy Metal" || g.C != 2 {
		t.Fatalf("genre %+v (all %+v)", g, d.Genres)
	}
	split := d.Albums[1]
	if split.D != 2 || strings.Join(split.TR, "|") != "A|B" || split.K != "Compilation" {
		t.Fatalf("split album %+v", split)
	}
	// a nested edition links to the album the library pages show
	kat := d.Albums[2]
	if !kat.R || kat.K != "Album" || kat.P != "Katatonia/2001 Last Fair Deal" {
		t.Fatalf("remaster %+v", kat)
	}
	if n := len(d.Genres); n != 4 { // heavy metal, rock, gothic metal, doom metal
		t.Fatalf("genres %+v", d.Genres)
	}
}
