// Package libtest builds small libraries for tests, from track descriptions alone.
package libtest

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// Track describes one test track. Its ID is "t" and its index, two digits ("t00", "t01", …).
type Track struct {
	Artist, Album, Year, Kind, Disc, No, Title string
	Seconds                                    float64
}

// Build makes a library of the given tracks. Every track sounds different (random embeddings), so recording groups
// come from title and length alone, as they mostly do on the real share. Album folders are "Artist/Year Album".
func Build(t testing.TB, tracks []Track) *library.Library {
	t.Helper()
	rng := rand.New(rand.NewPCG(3, 4))
	blob := func(n int) []byte {
		b := make([]byte, 2*n)
		for k := range n {
			// a float16 in ±[1, 2): exponent 15, random mantissa and sign
			binary.LittleEndian.PutUint16(b[2*k:], uint16(0x3C00|rng.IntN(1024)|rng.IntN(2)<<15))
		}
		return b
	}
	var rows []store.Track
	for k, s := range tracks {
		folder := s.Artist + "/" + s.Year + " " + s.Album
		rows = append(rows, store.Track{
			TrackID: fmt.Sprintf("t%02d", k), Path: fmt.Sprintf("%s/%s - %s.mp3", folder, s.No, s.Title),
			Artist: s.Artist, AlbumPath: folder, AlbumFolder: folder, Album: s.Album, Year: s.Year, Kind: s.Kind,
			Disc: s.Disc, TrackNo: s.No, Title: s.Title, Duration: s.Seconds,
			Embedding: blob(library.RawDim), Styles: blob(library.NStyles), AnalyzerVersion: 2,
		})
	}
	const dim = 8
	f32 := func(v []float32) string {
		b := make([]byte, 4*len(v))
		for i, x := range v {
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	w := make([]float32, library.RawDim*dim)
	for i := range w {
		w[i] = float32(rng.NormFloat64())
	}
	classes := make([]string, library.NStyles)
	for i := range classes {
		classes[i] = fmt.Sprintf("Rock---Style %d", i)
	}
	doc, _ := json.Marshal(map[string]any{"version": 1, "dim_in": library.RawDim, "dim_out": dim,
		"mean": f32(make([]float32, library.RawDim)), "w": f32(w), "classes": classes})
	proj, err := library.ParseProjection(doc)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := library.Build(rows, proj)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

// Tarja is a small discography with the cases playlists care about: an intro, a single with an album song, its
// radio edit and a song of its own, a live album, and a compilation copy; plus two Nightwish songs.
var Tarja = []Track{
	{"Tarja", "My Winter Storm", "2007", "Album", "", "1", "Ite, Missa Est", 60},              // t00 intro
	{"Tarja", "My Winter Storm", "2007", "Album", "", "2", "I Walk Alone", 236},               // t01
	{"Tarja", "My Winter Storm", "2007", "Album", "", "3", "Boy and the Ghost", 262},          // t02
	{"Tarja", "I Walk Alone (Single)", "2007", "Single", "", "1", "I Walk Alone", 236},        // t03 same recording
	{"Tarja", "I Walk Alone (Single)", "2007", "Single", "", "2", "I Walk Alone (Edit)", 200}, // t04 radio edit
	{"Tarja", "I Walk Alone (Single)", "2007", "Single", "", "3", "Damned and Divine", 300},   // t05 single-only song
	{"Tarja", "Act I (Live)", "2012", "Live", "1", "1", "I Walk Alone (Live)", 290},           // t06 live recording
	{"Tarja", "Act I (Live)", "2012", "Live", "2", "1", "Boy and the Ghost (Live)", 300},      // t07
	{"Tarja", "Best Of (Compilation)", "2020", "Album", "", "1", "Boy and the Ghost", 262},    // t08 compilation copy
	{"Nightwish", "Once", "2004", "Album", "", "1", "Dark Chest of Wonders", 268},             // t09
	{"Nightwish", "Once", "2004", "Album", "", "2", "Wish I Had an Angel", 245},               // t10
}
