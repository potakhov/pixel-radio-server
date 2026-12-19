// Package playlist turns a playlist's rows into the songs it plays: a track row is its track, or the
// same song from the release that replaced it; a live artist row is that artist's songs as they are today. Every
// recording plays once, whichever rows bring it.
package playlist

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// Entry is one song of a playlist as it plays.
type Entry struct {
	Item     int64 // the row it comes from
	Track    int   // library index; -1: the row's track is gone and nothing replaced it
	Live     bool  // from a live artist row
	Replaced bool  // the row's own track is gone; this is the same song from the release that replaced it
}

// maxReplaceDiff: a replacement is the same recording, so its length is within this many seconds (a live version or
// a radio edit of the song is not a replacement).
const maxReplaceDiff = 10.0

// Expand lists a playlist's songs in order. hidden: per live artist row, the track IDs hidden from it.
func Expand(lib *library.Library, items []store.PlaylistItem, hidden map[int64][]string) []Entry {
	var out []Entry
	seen := map[int32]bool{} // recording groups already in
	add := func(e Entry) {
		if e.Track >= 0 {
			if seen[lib.Group[e.Track]] {
				return
			}
			seen[lib.Group[e.Track]] = true
		}
		out = append(out, e)
	}
	for _, it := range items {
		switch it.Kind {
		case "track":
			if i, ok := lib.ByID[it.Ref]; ok {
				add(Entry{Item: it.ID, Track: i})
			} else if i := Resolve(lib, it); i >= 0 {
				add(Entry{Item: it.ID, Track: i, Replaced: true})
			} else {
				add(Entry{Item: it.ID, Track: -1})
			}
		case "artist":
			a, ok := lib.ArtistIndex(it.Ref)
			if !ok {
				continue
			}
			skip := map[int32]bool{}
			for _, id := range hidden[it.ID] {
				if i, ok := lib.ByID[id]; ok {
					skip[lib.Group[i]] = true
				}
			}
			for _, i := range ArtistSongs(lib, a) {
				if !skip[lib.Group[i]] {
					add(Entry{Item: it.ID, Track: i, Live: true})
				}
			}
		}
	}
	return out
}

// Resolve finds the track that took a gone row's place: the same artist and song, the same album name first, then
// the closest length (within maxReplaceDiff). -1 when there is none.
func Resolve(lib *library.Library, it store.PlaylistItem) int {
	a, ok := lib.ArtistIndex(it.Artist)
	if !ok || it.Title == "" {
		return -1
	}
	key := library.TitleKey(it.Title)
	best, bestScore := -1, math.Inf(1)
	for _, i32 := range lib.ByArtist[a] {
		i := int(i32)
		t := lib.Tracks[i]
		if library.TitleKey(t.Title) != key {
			continue
		}
		d := math.Abs(t.Duration - it.Duration)
		if it.Duration > 0 && d > maxReplaceDiff {
			continue
		}
		score := d
		if !strings.EqualFold(t.Album, it.Album) {
			score += 1000 // another album only when this one has no copy
		}
		if score < bestScore || score == bestScore && best >= 0 && lib.Better(i, best) {
			best, bestScore = i, score
		}
	}
	return best
}

// ArtistSongs is what adding a whole artist brings, in discography order: every recording once, its best copy
// (studio album over compilation, then the original over an edition); intros, interludes and demos left out; a
// single's or EP's song only when no album has it. Live recordings stay: they are recordings of their own.
func ArtistSongs(lib *library.Library, a int) []int {
	best := map[int32]int{}
	for _, i32 := range lib.ByArtist[a] {
		i := int(i32)
		t := lib.Tracks[i]
		if library.IsIntro(t) || library.ReleaseType(t) == "demo" {
			continue
		}
		g := lib.Group[i]
		if b, ok := best[g]; !ok || lib.Better(i, b) {
			best[g] = i
		}
	}
	onAlbum := map[int32]bool{}
	for _, i := range best {
		if !minor(lib.Tracks[i]) {
			onAlbum[lib.Song[i]] = true
		}
	}
	var out []int
	for _, i := range best {
		if minor(lib.Tracks[i]) && onAlbum[lib.Song[i]] {
			continue
		}
		out = append(out, i)
	}
	SortDiscography(lib, out)
	return out
}

func minor(t library.Track) bool {
	rt := library.ReleaseType(t)
	return rt == "single" || rt == "ep"
}

// AlbumTracks is an album's tracks (every disc, intros included), in disc and track order. albumPath is the
// album's folder as the library pages name it (Artist/YYYY Album); a folder below it counts as the album. Apps that
// kept an older library document may still send backslashes.
func AlbumTracks(lib *library.Library, albumPath string) []int {
	albumPath = strings.Trim(strings.ReplaceAll(albumPath, `\`, "/"), "/")
	var out []int
	for i, t := range lib.Tracks {
		if strings.EqualFold(t.Folder, albumPath) || strings.EqualFold(t.AlbumPath, albumPath) ||
			hasPrefixFold(t.AlbumPath, albumPath+"/") {
			out = append(out, i)
		}
	}
	SortDiscography(lib, out)
	return out
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// SortDiscography orders tracks by year, album, disc and track number.
func SortDiscography(lib *library.Library, idx []int) {
	num := func(s string) int {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			return 1 << 20
		}
		return n
	}
	sort.SliceStable(idx, func(x, y int) bool {
		a, b := lib.Tracks[idx[x]], lib.Tracks[idx[y]]
		if a.Year != b.Year {
			return a.Year < b.Year
		}
		if a.AlbumPath != b.AlbumPath {
			return a.AlbumPath < b.AlbumPath
		}
		if da, db := num(a.Disc), num(b.Disc); da != db {
			return da < db
		}
		if na, nb := num(a.TrackNo), num(b.TrackNo); na != nb {
			return na < nb
		}
		return a.Title < b.Title
	})
}

// New picks the tracks a playlist doesn't have yet: a recording it already plays (from any row, any release) is
// skipped, and so is a repeat within the batch. It returns them as rows, with how many were skipped.
func New(lib *library.Library, have []Entry, tracks []int) ([]store.PlaylistItem, int) {
	seen := map[int32]bool{}
	for _, e := range have {
		if e.Track >= 0 {
			seen[lib.Group[e.Track]] = true
		}
	}
	var out []store.PlaylistItem
	skipped := 0
	for _, i := range tracks {
		if seen[lib.Group[i]] {
			skipped++
			continue
		}
		seen[lib.Group[i]] = true
		out = append(out, Item(lib, i))
	}
	return out, skipped
}

// Item is the row for a track, with what it is, so the row can find the song again if the track's ID goes.
func Item(lib *library.Library, i int) store.PlaylistItem {
	t := lib.Tracks[i]
	return store.PlaylistItem{Kind: "track", Ref: t.ID, Artist: t.Artist, Title: t.Title, Album: t.Album, Duration: t.Duration}
}
