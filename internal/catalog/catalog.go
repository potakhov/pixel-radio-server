// Package catalog builds the music catalog page's data: the whole collection by album, with artists, genres and track
// titles, from the server's library. Albums and artists link to the library's own pages; artists and genres match by
// name.
package catalog

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/library"
)

// Data is what the page reads.
type Data struct {
	Generated string  `json:"generated"`
	Totals    Totals  `json:"totals"`
	Artists   []Named `json:"artists"`
	Genres    []Named `json:"genres"`
	Albums    []Album `json:"albums"`
}

type Totals struct {
	Artists int     `json:"artists"`
	Albums  int     `json:"albums"`
	Tracks  int     `json:"tracks"`
	GB      float64 `json:"gb"`
}

// Named is an artist (C = albums) or a genre (C = tracks).
type Named struct {
	N string `json:"n"`
	C int    `json:"c"`
}

type Album struct {
	A  int      `json:"a"` // index into Artists
	P  string   `json:"p"` // album folder, Artist\Folder: the library's album page is #/album/<P>
	N  string   `json:"n"`
	Y  *int     `json:"y"`
	K  string   `json:"k"` // kind: Album, EP, Single, Live, Compilation…
	R  bool     `json:"r"` // reissue or remaster
	T  int      `json:"t"` // tracks
	D  int      `json:"d"` // discs
	MB int      `json:"mb"`
	G  []int    `json:"g"`  // its top three genres, indexes into Genres
	M  string   `json:"m"`  // newest file date, YYYY-MM-DD
	TR []string `json:"tr"` // track titles in disc/track order
}

var reissueRe = regexp.MustCompile(`(?i)\b(reissue|remaster(ed)?)\b`)

// leadingInt reads 2 from "2", "02" or "2/3"; 0 when there is none.
func leadingInt(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

type albumAcc struct {
	artist, path, folder, name, year, kind string
	tracks                                 int
	bytes                                  int64
	discs                                  map[string]bool
	genres                                 map[string]int // by genreKey
	mtime                                  string
	titles                                 []titled
}

type titled struct {
	d, n int
	t    string
}

// Build makes the page's data from a library.
func Build(lib *library.Library, now time.Time) *Data {
	d := &Data{Generated: now.Format("2006-01-02 15:04"), Artists: []Named{}, Genres: []Named{}, Albums: []Album{}}
	// Names match case-insensitively: "Death metal" and "Death Metal" are one genre, shown as first spelled.
	var order []*albumAcc
	byPath := map[string]*albumAcc{}
	genreTracks := map[string]int{}
	genreName := map[string]string{} // genreKey -> first spelling
	rows := 0
	for _, t := range lib.Tracks {
		rows++
		key := strings.ToLower(t.AlbumPath)
		al := byPath[key]
		if al == nil {
			al = &albumAcc{artist: t.Artist, path: key, folder: t.Folder, name: t.Album, year: t.Year, kind: t.Kind,
				discs: map[string]bool{}, genres: map[string]int{}}
			byPath[key] = al
			order = append(order, al)
		}
		al.tracks++
		al.bytes += t.Size
		if t.Disc != "" {
			al.discs[t.Disc] = true
		}
		for _, g := range strings.Split(t.Genres, ";") {
			if g = strings.TrimSpace(g); g == "" {
				continue
			}
			k := strings.ToLower(g)
			if _, ok := genreName[k]; !ok {
				genreName[k] = g
			}
			al.genres[k]++
			genreTracks[k]++
		}
		if t.Mtime > al.mtime {
			al.mtime = t.Mtime
		}
		al.titles = append(al.titles, titled{leadingInt(t.Disc), leadingInt(t.TrackNo), t.Title})
	}

	artistIdx, genreIdx := map[string]int{}, map[string]int{}
	totalMB := 0
	for _, al := range order {
		ai, ok := artistIdx[strings.ToLower(al.artist)]
		if !ok {
			ai = len(d.Artists)
			artistIdx[strings.ToLower(al.artist)] = ai
			d.Artists = append(d.Artists, Named{N: al.artist})
		}
		d.Artists[ai].C++

		type gc struct {
			g string
			c int
		}
		var gs []gc
		for k, c := range al.genres {
			gs = append(gs, gc{k, c})
		}
		sort.Slice(gs, func(i, j int) bool {
			return gs[i].c > gs[j].c || (gs[i].c == gs[j].c && genreName[gs[i].g] < genreName[gs[j].g])
		})
		gi := []int{}
		for k := 0; k < len(gs) && k < 3; k++ {
			idx, ok := genreIdx[gs[k].g]
			if !ok {
				idx = len(d.Genres)
				genreIdx[gs[k].g] = idx
				d.Genres = append(d.Genres, Named{N: genreName[gs[k].g]})
			}
			gi = append(gi, idx)
		}

		sort.SliceStable(al.titles, func(i, j int) bool {
			if al.titles[i].d != al.titles[j].d {
				return al.titles[i].d < al.titles[j].d
			}
			return al.titles[i].n < al.titles[j].n
		})
		titles := make([]string, len(al.titles))
		for k, t := range al.titles {
			titles[k] = t.t
		}
		a := Album{A: ai, P: al.folder, N: al.name, K: al.kind, R: reissueRe.MatchString(al.name), T: al.tracks, D: len(al.discs),
			MB: int(math.Round(float64(al.bytes) / (1 << 20))), G: gi, TR: titles}
		if a.K == "" {
			a.K = "Album"
		}
		if len(al.year) == 4 {
			if y, err := strconv.Atoi(al.year); err == nil {
				a.Y = &y
			}
		}
		if len(al.mtime) >= 10 {
			a.M = al.mtime[:10]
		}
		totalMB += a.MB
		d.Albums = append(d.Albums, a)
	}
	// the cloud weighs genres by tracks over the whole catalog, and lists genres no album has in its top three
	var rest []string
	for k := range genreTracks {
		if _, ok := genreIdx[k]; !ok {
			rest = append(rest, k)
		}
	}
	sort.Slice(rest, func(i, j int) bool { return genreName[rest[i]] < genreName[rest[j]] })
	for _, k := range rest {
		genreIdx[k] = len(d.Genres)
		d.Genres = append(d.Genres, Named{N: genreName[k]})
	}
	for k := range d.Genres {
		d.Genres[k].C = genreTracks[strings.ToLower(d.Genres[k].N)]
	}
	d.Totals = Totals{Artists: len(d.Artists), Albums: len(d.Albums), Tracks: rows, GB: math.Round(float64(totalMB)/1024*10) / 10}
	return d
}

// ---------------------------------------------------------------- serving

// Page is one built catalog, ready to send.
type Page struct {
	JSON, Gzip []byte
	ETag       string
	lib        *library.Library
}

// Service keeps the built catalog, rebuilt when the library changes.
type Service struct {
	Library func() *library.Library
	Log     *slog.Logger

	mu  sync.Mutex
	cur *Page
}

// ErrNoCatalog means there is no library yet.
var ErrNoCatalog = errors.New("no library yet: the analyzer hasn't sent one")

// Get returns the current catalog, building it first when the library has changed.
func (s *Service) Get() (*Page, error) {
	lib := s.Library()
	if lib == nil {
		return nil, ErrNoCatalog
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != nil && s.cur.lib == lib {
		return s.cur, nil
	}
	t0 := time.Now()
	d := Build(lib, time.Now())
	js, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	var gz bytes.Buffer
	w, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	w.Write(js)
	w.Close()
	sum := sha256.Sum256(js)
	s.cur = &Page{JSON: js, Gzip: gz.Bytes(), ETag: `"` + hex.EncodeToString(sum[:8]) + `"`, lib: lib}
	if s.Log != nil {
		s.Log.Info("catalog built", "albums", d.Totals.Albums, "tracks", d.Totals.Tracks, "kb", len(js)/1024,
			"gzip_kb", gz.Len()/1024, "took", time.Since(t0).Round(time.Millisecond))
	}
	return s.cur, nil
}
