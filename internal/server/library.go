package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/playlist"
	"github.com/potakhov/pixel-radio-server/internal/radio"
)

// The library pages: everything the radio can play, by artist and album, with every song, so the page
// searches and browses without another round trip. Built once per library load, gzipped, with an ETag.

type libArtist struct {
	Name     string `json:"n"`
	Releases int    `json:"r"`
	Songs    int    `json:"s"`
	Photo    bool   `json:"p,omitempty"` // the artist folder has a photo
}

type libAlbum struct {
	Path   string `json:"p"` // the album folder, Artist/YYYY Album (what "add the album" names)
	Artist int    `json:"a"` // index into artists
	Name   string `json:"n"`
	Year   string `json:"y"`
	Type   string `json:"t"` // album | ep | single | live | compilation | demo
	Cover  string `json:"c"` // a track ID whose cover is the album's
	Tracks int    `json:"k"`
	Genres []int  `json:"g,omitempty"` // indexes into genres: every genre tag of the album's songs
}

// libSong is [track ID, title, album index, disc, track number, seconds, intro (0/1)].
type libSong [7]any

type libraryDoc struct {
	Artists []libArtist `json:"artists"`
	Albums  []libAlbum  `json:"albums"`
	Songs   []libSong   `json:"songs"`
	Genres  []string    `json:"genres"` // the genre tags, sorted; albums name them by index
}

type libraryCache struct {
	mu   sync.Mutex
	lib  *library.Library
	json []byte
	gz   []byte
	etag string
}

var yearPrefix = regexp.MustCompile(`^\d{4}\s*[-–]?\s*`)

func buildLibraryDoc(s *Server, lib *library.Library) libraryDoc {
	doc := libraryDoc{Artists: make([]libArtist, len(lib.Artists)), Genres: []string{}}
	albumIdx := map[string]int{}
	albumGenres := map[int]map[string]bool{}
	genreSet := map[string]bool{}
	var order []int
	for i := range lib.Tracks {
		order = append(order, i)
	}
	playlist.SortDiscography(lib, order)
	for _, i := range order {
		t := lib.Tracks[i]
		folder := t.Folder
		k, ok := albumIdx[strings.ToLower(folder)]
		if !ok {
			name := folder[strings.LastIndex(folder, "/")+1:] // the folder's own name, YYYY Album
			if t.AlbumPath == folder && t.Album != "" {
				name = t.Album // the scanner's name for it (the folder's, or the tags')
			}
			al := libAlbum{Path: folder, Artist: int(lib.ArtistOf[i]), Name: yearPrefix.ReplaceAllString(name, ""), Year: t.Year,
				Cover: t.ID}
			al.Type = library.ReleaseType(library.Track{Album: al.Name, Kind: t.Kind})
			if al.Name == "" {
				al.Name = name
			}
			k = len(doc.Albums)
			albumIdx[strings.ToLower(folder)] = k
			doc.Albums = append(doc.Albums, al)
			doc.Artists[lib.ArtistOf[i]].Releases++
		}
		doc.Albums[k].Tracks++
		for _, g := range strings.Split(t.Genres, ";") {
			if g = strings.TrimSpace(g); g != "" {
				if albumGenres[k] == nil {
					albumGenres[k] = map[string]bool{}
				}
				albumGenres[k][g], genreSet[g] = true, true
			}
		}
		doc.Artists[lib.ArtistOf[i]].Songs++
		disc, _ := strconv.Atoi(t.Disc)
		no, _ := strconv.Atoi(t.TrackNo)
		intro := 0
		if library.IsIntro(t) {
			intro = 1
		}
		doc.Songs = append(doc.Songs, libSong{t.ID, t.Title, k, disc, no, int(t.Duration + 0.5), intro})
	}
	for g := range genreSet {
		doc.Genres = append(doc.Genres, g)
	}
	sort.Strings(doc.Genres)
	genreIdx := make(map[string]int, len(doc.Genres))
	for i, g := range doc.Genres {
		genreIdx[g] = i
	}
	for k, gs := range albumGenres {
		for g := range gs {
			doc.Albums[k].Genres = append(doc.Albums[k].Genres, genreIdx[g])
		}
		sort.Ints(doc.Albums[k].Genres)
	}
	for a, name := range lib.Artists {
		doc.Artists[a].Name = name
		doc.Artists[a].Photo = len(lib.ByArtist[a]) > 0 && s.artistArtPath(lib, a, "photo") != ""
	}
	return doc
}

// libraryData serves the library document.
func (s *Server) libraryData(w http.ResponseWriter, r *http.Request) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
	c := &s.libDoc
	c.mu.Lock()
	if c.lib != lib {
		b, _ := json.Marshal(buildLibraryDoc(s, lib))
		var gz bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
		zw.Write(b)
		zw.Close()
		h := sha1.Sum(b)
		c.lib, c.json, c.gz, c.etag = lib, b, gz.Bytes(), `"`+hex.EncodeToString(h[:8])+`"`
	}
	body, gzBody, etag := c.json, c.gz, c.etag
	c.mu.Unlock()
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Vary", "Accept-Encoding")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		w.Write(gzBody)
		return
	}
	w.Write(body)
}

// artistPageOut is what an artist page shows besides the discography (which comes from the library document).
type artistPageOut struct {
	Name      string        `json:"name"`
	Bio       string        `json:"bio"`
	Tags      []string      `json:"tags"`
	URL       string        `json:"url"`        // the bio's page, credited under it
	BioSource string        `json:"bio_source"` // wikipedia | last.fm
	Art       []string      `json:"art"`        // which of photo, backdrop, logo the folder has
	Similar   []similarOut  `json:"similar"`
	Liked     int           `json:"liked"`    // this artist's songs the user likes, anywhere
	Stations  []stationRef  `json:"stations"` // the user's stations seeded with this artist
	Playlists []playlistRef `json:"playlists"`
}

// An artist page lists up to this many similar artists from the library, then this many from outside it.
const maxSimilarInLibrary, maxSimilarOutside = 8, 3

type similarOut struct {
	Name      string  `json:"name"`
	InLibrary bool    `json:"in_library"`
	W         float32 `json:"w"`
}

type stationRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type playlistRef = stationRef

func (s *Server) artistPage(w http.ResponseWriter, r *http.Request) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
	a, ok := lib.ArtistIndex(r.PathValue("name"))
	if !ok {
		httpError(w, http.StatusNotFound, "no such artist")
		return
	}
	name := lib.Artists[a]
	out := artistPageOut{Name: name, Tags: []string{}, Art: []string{}, Similar: []similarOut{}, Stations: []stationRef{},
		Playlists: []playlistRef{}}
	if inf, ok := s.artistInfo(r, name); ok {
		out.Bio, out.Tags, out.URL, out.BioSource = inf.Bio, inf.Tags, inf.URL, inf.Source
	}
	for _, k := range []string{"photo", "backdrop", "logo"} {
		if s.artistArtPath(lib, a, k) != "" {
			out.Art = append(out.Art, k)
		}
	}
	// similar artists: the ones we have first (linked on the page), then a few we don't (shown, unlinked)
	if g := lib.Graph; g != nil {
		for _, e := range g.Out[a] {
			out.Similar = append(out.Similar, similarOut{Name: lib.Artists[e.To], InLibrary: true, W: e.W})
			if len(out.Similar) == maxSimilarInLibrary {
				break
			}
		}
		if a < len(g.Outside) {
			for k, e := range g.Outside[a] {
				if k == maxSimilarOutside {
					break
				}
				out.Similar = append(out.Similar, similarOut{Name: e.Name, W: e.W})
			}
		}
	}
	u := userFrom(r)
	if acct, err := s.engine.AccountInsight(r.Context(), u.ID); err == nil {
		for _, l := range acct.Liked {
			if strings.EqualFold(l.Track.Artist, name) {
				out.Liked++
			}
		}
	} else if err != radio.ErrNoLibrary {
		s.fail(w, err)
		return
	}
	sts, err := s.store.Stations(r.Context(), u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, st := range sts {
		for _, seed := range st.Seeds {
			if strings.EqualFold(seed, name) {
				out.Stations = append(out.Stations, stationRef{st.ID, st.Name})
				break
			}
		}
	}
	ps, err := s.store.Playlists(r.Context(), u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, p := range ps {
		_, es, err := s.expand(r.Context(), lib, p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, e := range es {
			if e.Track >= 0 && int(lib.ArtistOf[e.Track]) == a {
				out.Playlists = append(out.Playlists, playlistRef{p.ID, p.Name})
				break
			}
		}
	}
	sort.Slice(out.Stations, func(i, j int) bool { return out.Stations[i].Name < out.Stations[j].Name })
	writeJSON(w, http.StatusOK, out)
}
