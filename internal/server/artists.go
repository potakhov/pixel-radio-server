package server

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // decode artist art saved as webp

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// Artist pages: the art in each artist folder (folder.jpg, artist.jpg, fanart.jpg and the like), biographies and
// genres the analyzer gets from Wikipedia and MusicBrainz (Last.fm before December 2026; those it keeps where
// Wikipedia has nothing), and thumbnails of the art and of album covers, cached in the data folder.

// ArtistInfo is what the analyzer pushes per artist (analyzer/graph.py info_doc).
type ArtistInfo struct {
	Bio    string   `json:"bio"`
	Tags   []string `json:"tags"`
	URL    string   `json:"url"`    // the page the bio comes from
	Source string   `json:"source"` // where the bio comes from: wikipedia | last.fm; the document's source when absent
}

type artistInfoDoc struct {
	Version int                   `json:"version"`
	Source  string                `json:"source"`
	Artists map[string]ArtistInfo `json:"artists"`
}

// artistInfos is the parsed document, by lower-cased artist name; loaded from the store on first use.
type artistInfos struct {
	mu     sync.Mutex
	loaded bool
	byName map[string]ArtistInfo
}

func (s *Server) artistInfo(r *http.Request, name string) (ArtistInfo, bool) {
	ai := &s.infos
	ai.mu.Lock()
	defer ai.mu.Unlock()
	if !ai.loaded {
		ai.byName = map[string]ArtistInfo{}
		if b, err := s.store.GetMeta(r.Context(), "artist_info"); err == nil {
			var doc artistInfoDoc
			if json.Unmarshal(b, &doc) == nil {
				for n, inf := range doc.Artists {
					if inf.Source == "" && inf.Bio != "" { // documents before per-artist sources: all Last.fm
						inf.Source = doc.Source
					}
					ai.byName[strings.ToLower(n)] = inf
				}
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			s.log.Warn("artist info unreadable", "err", err)
		}
		ai.loaded = true
	}
	inf, ok := ai.byName[strings.ToLower(name)]
	return inf, ok
}

// importArtists stores the analyzer's artist info document.
func (s *Server) importArtists(w http.ResponseWriter, r *http.Request) {
	body, err := readAll(w, r, 16<<20)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	var doc artistInfoDoc
	if err := json.Unmarshal(body, &doc); err != nil || doc.Version != 1 {
		httpError(w, http.StatusBadRequest, "want an artist info document, version 1")
		return
	}
	if err := s.store.SetMeta(r.Context(), "artist_info", body); err != nil {
		s.fail(w, err)
		return
	}
	s.infos.mu.Lock()
	s.infos.loaded = false
	s.infos.mu.Unlock()
	bios := 0
	for _, a := range doc.Artists {
		if a.Bio != "" {
			bios++
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"artists": len(doc.Artists), "with_bio": bios})
}

// artistArtFiles: an artist folder's pictures (the names Kodi, Jellyfin and Plex use).
var artistArtFiles = map[string][]string{
	"photo":    {"folder.jpg", "folder.png", "folder.webp", "artist.jpg", "artist.png"},
	"backdrop": {"backdrop.jpg", "backdrop.png", "backdrop.webp", "fanart.jpg", "fanart.png"},
	"logo":     {"logo.png", "logo.jpg", "logo.webp"},
}

// artistDir is the artist's own folder, when the library has one: the folder an album folder of theirs sits in, or the
// first folder of their tracks' paths, named after them. "" for libraries laid out some other way (by album, by
// genre), so an unrelated folder's picture never shows as an artist's.
func (s *Server) artistDir(lib *library.Library, a int) string {
	name := lib.Artists[a]
	for _, i := range lib.ByArtist[a] {
		t := lib.Tracks[i]
		folder := t.Folder
		if k := strings.LastIndex(folder, "/"); k > 0 && strings.EqualFold(path.Base(folder[:k]), name) {
			return filepath.Join(s.cfg.MusicRoot, filepath.FromSlash(folder[:k]))
		}
		if first, _, ok := strings.Cut(t.Path, "/"); ok && strings.EqualFold(first, name) {
			return filepath.Join(s.cfg.MusicRoot, first)
		}
	}
	return ""
}

// artistArtPath finds one kind of the artist's art; "" when the folder has none.
func (s *Server) artistArtPath(lib *library.Library, a int, kind string) string {
	dir := s.artistDir(lib, a)
	if dir == "" {
		return ""
	}
	if p := findFile(dir, artistArtFiles[kind]); p != "" {
		return p
	}
	return ""
}

// findFile is the first of names in dir, matched case-insensitively (Folder.jpg, COVER.JPG); "" when none is there.
func findFile(dir string, names []string) string {
	for _, n := range names {
		if fi, err := os.Stat(filepath.Join(dir, n)); err == nil && !fi.IsDir() {
			return filepath.Join(dir, n)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, n := range names {
		for _, e := range entries {
			if !e.IsDir() && strings.EqualFold(e.Name(), n) {
				return filepath.Join(dir, e.Name())
			}
		}
	}
	return ""
}

// artistArt serves an artist's photo, backdrop or logo; ?w= for a thumbnail.
func (s *Server) artistArt(w http.ResponseWriter, r *http.Request) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
	a, ok := lib.ArtistIndex(r.PathValue("name"))
	if !ok {
		httpError(w, http.StatusNotFound, "no such artist")
		return
	}
	kind := r.PathValue("kind")
	if artistArtFiles[kind] == nil {
		httpError(w, http.StatusNotFound, "art is photo, backdrop or logo")
		return
	}
	path := s.artistArtPath(lib, a, kind)
	if path == "" {
		httpError(w, http.StatusNotFound, "no "+kind)
		return
	}
	s.serveImage(w, r, path)
}

// thumbWidths are the thumbnail sizes served; a request snaps up to the next one (bounding the cache).
var thumbWidths = []int{160, 320, 640, 1280}

func thumbWidth(q string) int {
	n, err := strconv.Atoi(q)
	if err != nil || n <= 0 {
		return 0
	}
	for _, t := range thumbWidths {
		if n <= t {
			return t
		}
	}
	return 0 // bigger than the biggest thumbnail: the original
}

// thumbSlots bounds how many thumbnails are made at once (a library page asks for dozens).
var thumbSlots = make(chan struct{}, 4)

// serveImage serves an image file, or with ?w= a thumbnail of it at most that wide, made once and kept in
// DATA_DIR/thumbs (keyed by the file, its size and time, and the width). A PNG stays a PNG (logos keep their
// transparency); anything else becomes a JPEG.
func (s *Server) serveImage(w http.ResponseWriter, r *http.Request, path string) {
	fi, err := os.Stat(path)
	if err != nil {
		httpError(w, http.StatusNotFound, "not available")
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	width := thumbWidth(r.URL.Query().Get("w"))
	if width == 0 {
		http.ServeFile(w, r, path)
		return
	}
	isPNG := strings.EqualFold(filepath.Ext(path), ".png")
	ext := ".jpg"
	if isPNG {
		ext = ".png"
	}
	h := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d|%d", path, fi.Size(), fi.ModTime().UnixNano(), width)))
	key := hex.EncodeToString(h[:])
	thumb := filepath.Join(s.cfg.DataDir, "thumbs", key[:2], key+ext)
	if _, err := os.Stat(thumb); err != nil {
		thumbSlots <- struct{}{}
		made, err := makeThumb(path, thumb, width, isPNG)
		<-thumbSlots
		if err != nil {
			s.log.Warn("thumbnail failed", "path", path, "err", err)
			http.ServeFile(w, r, path)
			return
		}
		if !made { // already small enough
			http.ServeFile(w, r, path)
			return
		}
	}
	http.ServeFile(w, r, thumb)
}

// makeThumb writes a copy of src at most width wide to dst. false: the image is no wider, so no thumbnail was made.
func makeThumb(src, dst string, width int, asPNG bool) (bool, error) {
	f, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return false, err
	}
	b := img.Bounds()
	if b.Dx() <= width {
		return false, nil
	}
	hgt := max(1, b.Dy()*width/b.Dx())
	out := image.NewRGBA(image.Rect(0, 0, width, hgt))
	draw.CatmullRom.Scale(out, out.Bounds(), img, b, draw.Src, nil)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), "thumb-*")
	if err != nil {
		return false, err
	}
	if asPNG {
		err = png.Encode(tmp, out)
	} else {
		err = jpeg.Encode(tmp, out, &jpeg.Options{Quality: 84})
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return false, err
	}
	return true, os.Rename(tmp.Name(), dst)
}
