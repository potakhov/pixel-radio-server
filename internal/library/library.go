// Package library builds the immutable, in-memory view of the analyzed catalog that the
// recommender works on: projected embeddings, style vectors, artists and the playability filters.
// It is a port of analyzer/station.py's load(); keep the two in step.
package library

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/store"
)

const (
	RawDim   = 1280 // Discogs-EffNet embedding width
	NStyles  = 400  // Discogs style classes
	MinTrack = 90.0 // seconds; shorter tracks are intros/interludes as far as a station is concerned
)

var (
	introRE       = regexp.MustCompile(`(?i)\b(intro|outro|interlude|prelude|intermezzo|prologue|epilogue)\b`)
	versionRE     = regexp.MustCompile(`\s*[\(\[][^)\]]*[\)\]]\s*`)
	liveRE        = regexp.MustCompile(`(?i)[\(\[][^)\]]*\blive\b|\blive (at|in|from)\b|\blive tracks\b|\bunplugged\b`)
	compilationRE = regexp.MustCompile(`(?i)compilation|best of|greatest|collection|anthology|split|\(\d{4}\s*-\s*\d{4}\)`)
	editionRE     = regexp.MustCompile(`(?i)edition|reissue|remaster|deluxe|bonus`)
	nonWordRE     = regexp.MustCompile(`[^\p{L}\p{N}_]+`)
)

// Projection maps raw 1280-d embeddings into the reduced space the recommender uses:
// y = normalize( normalize(x - Mean) · W ), with W stored row-major as [RawDim][Dim].
type Projection struct {
	Dim     int
	Mean    []float32
	W       []float32
	Classes []string // Discogs style names, "Rock---Gothic Metal"
}

type projectionWire struct {
	Version int      `json:"version"`
	DimIn   int      `json:"dim_in"`
	DimOut  int      `json:"dim_out"`
	Mean    string   `json:"mean"` // base64 float32 LE [dim_in]
	W       string   `json:"w"`    // base64 float32 LE [dim_in][dim_out]
	Classes []string `json:"classes"`
}

// ParseProjection decodes the analyzer's projection document (see analyzer/push.py).
func ParseProjection(b []byte) (Projection, error) {
	var w projectionWire
	if err := json.Unmarshal(b, &w); err != nil {
		return Projection{}, err
	}
	if w.DimIn != RawDim || w.DimOut <= 0 || w.DimOut > RawDim {
		return Projection{}, fmt.Errorf("projection: unexpected shape %dx%d", w.DimIn, w.DimOut)
	}
	mean, err := f32s(w.Mean, w.DimIn)
	if err != nil {
		return Projection{}, fmt.Errorf("projection mean: %w", err)
	}
	mat, err := f32s(w.W, w.DimIn*w.DimOut)
	if err != nil {
		return Projection{}, fmt.Errorf("projection w: %w", err)
	}
	if len(w.Classes) != NStyles {
		return Projection{}, fmt.Errorf("projection: want %d style classes, got %d", NStyles, len(w.Classes))
	}
	return Projection{Dim: w.DimOut, Mean: mean, W: mat, Classes: w.Classes}, nil
}

func f32s(b64 string, n int) ([]float32, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, err
	}
	if len(raw) != 4*n {
		return nil, fmt.Errorf("want %d floats, got %d bytes", n, len(raw))
	}
	out := make([]float32, n)
	for i := range out {
		out[i] = math.Float32frombits(uint32(raw[4*i]) | uint32(raw[4*i+1])<<8 | uint32(raw[4*i+2])<<16 | uint32(raw[4*i+3])<<24)
	}
	return out, nil
}

// Track is the metadata the recommender and API need (no blobs).
type Track struct {
	ID        string
	Path      string // under the music folder, forward slashes
	Artist    string
	AlbumPath string
	Folder    string // the album as the library pages show it (store.Track.AlbumFolder)
	Size      int64
	Mtime     string
	Album     string
	Year      string
	Kind      string
	Disc      string
	TrackNo   string
	Title     string
	Duration  float64
	LUFS      *float64
	Peak      *float64
	Genres    string // the file's genre tags, ";"-separated (the catalog's)
}

// Library is immutable once built; swap a new one in when the catalog changes.
type Library struct {
	Tracks    []Track
	Dim       int
	Emb       []float32 // [n][Dim], unit length
	StyleRaw  []float32 // [n][NStyles], sqrt of the style probabilities
	StyleNorm []float32 // StyleRaw rows normalized to unit length
	ArtistOf  []int32
	Artists   []string
	ByArtist  [][]int32 // track indexes per artist
	Centroids []float32 // [nArtists][Dim], unit length
	// Playable masks: intros, demos and duplicates removed; one with live recordings removed too.
	PlayableStudio []bool
	PlayableLive   []bool
	Song           []int32 // same artist + normalized title, across releases
	Group          []int32 // recording group: one recording across releases (a live version is its own)
	Album          []int32 // album_path id
	ByID           map[string]int
	Classes        []string // style names, short form ("Gothic Metal")
	Graph          *Graph   // listener-based artist graph; nil until the analyzer has pushed one
	artistIdx      map[string]int
	LoadedAt       time.Time
}

// Build constructs a Library from present tracks and the projection.
func Build(tracks []store.Track, proj Projection) (*Library, error) {
	if len(tracks) == 0 {
		return nil, errors.New("library: no analyzed tracks")
	}
	n, d := len(tracks), proj.Dim
	lib := &Library{
		Tracks: make([]Track, n), Dim: d,
		Emb: make([]float32, n*d), StyleRaw: make([]float32, n*NStyles), StyleNorm: make([]float32, n*NStyles),
		ArtistOf: make([]int32, n), Song: make([]int32, n), Group: make([]int32, n), Album: make([]int32, n),
		ByID: make(map[string]int, n), artistIdx: map[string]int{}, LoadedAt: time.Now(),
	}
	for _, c := range proj.Classes {
		if k := strings.LastIndex(c, "---"); k >= 0 {
			c = c[k+3:]
		}
		lib.Classes = append(lib.Classes, c)
	}
	raw := make([]float32, RawDim)
	for i, t := range tracks {
		if len(t.Embedding) != 2*RawDim || len(t.Styles) != 2*NStyles {
			return nil, fmt.Errorf("library: track %s has malformed blobs", t.TrackID)
		}
		folder := t.AlbumFolder
		if folder == "" {
			folder = t.AlbumPath
		}
		lib.Tracks[i] = Track{ID: t.TrackID, Path: t.Path, Artist: t.Artist, AlbumPath: t.AlbumPath, Folder: folder,
			Size: t.Size, Mtime: t.Mtime, Album: t.Album,
			Year: t.Year, Kind: t.Kind, Disc: t.Disc, TrackNo: t.TrackNo, Title: t.Title, Duration: t.Duration, LUFS: t.LUFS, Peak: t.Peak, Genres: t.Genres}
		lib.ByID[t.TrackID] = i
		// project: normalize(x - mean), then W, then normalize
		for k := 0; k < RawDim; k++ {
			raw[k] = f16(t.Embedding[2*k:]) - proj.Mean[k]
		}
		normalize(raw)
		out := lib.Emb[i*d : (i+1)*d]
		for k := 0; k < RawDim; k++ {
			xk := raw[k]
			if xk == 0 {
				continue
			}
			row := proj.W[k*d : (k+1)*d]
			for j := range out {
				out[j] += xk * row[j]
			}
		}
		normalize(out)
		sr := lib.StyleRaw[i*NStyles : (i+1)*NStyles]
		for k := range sr {
			sr[k] = float32(math.Sqrt(math.Max(0, float64(f16(t.Styles[2*k:])))))
		}
		sn := lib.StyleNorm[i*NStyles : (i+1)*NStyles]
		copy(sn, sr)
		normalize(sn)
	}

	// artists
	names := map[string]bool{}
	for _, t := range lib.Tracks {
		names[t.Artist] = true
	}
	for a := range names {
		lib.Artists = append(lib.Artists, a)
	}
	sort.Strings(lib.Artists)
	for i, a := range lib.Artists {
		lib.artistIdx[strings.ToLower(a)] = i
	}
	lib.ByArtist = make([][]int32, len(lib.Artists))
	for i, t := range lib.Tracks {
		a := lib.artistIdx[strings.ToLower(t.Artist)]
		lib.ArtistOf[i] = int32(a)
		lib.ByArtist[a] = append(lib.ByArtist[a], int32(i))
	}
	lib.Centroids = make([]float32, len(lib.Artists)*d)
	for a, idx := range lib.ByArtist {
		c := lib.Centroids[a*d : (a+1)*d]
		for _, i := range idx {
			e := lib.Emb[int(i)*d : (int(i)+1)*d]
			for j := range c {
				c[j] += e[j]
			}
		}
		normalize(c)
	}

	// songs, albums, recording groups
	songIDs := map[string]int32{}
	albumIDs := map[string]int32{}
	keys := make([]string, n)
	for i, t := range lib.Tracks {
		keys[i] = strconv.Itoa(int(lib.ArtistOf[i])) + "\x00" + TitleKey(t.Title)
		if _, ok := songIDs[keys[i]]; !ok {
			songIDs[keys[i]] = int32(len(songIDs))
		}
		lib.Song[i] = songIDs[keys[i]]
		if _, ok := albumIDs[t.AlbumPath]; !ok {
			albumIDs[t.AlbumPath] = int32(len(albumIDs))
		}
		lib.Album[i] = albumIDs[t.AlbumPath]
	}
	group := lib.recordingGroups(keys)
	for i, g := range group {
		lib.Group[i] = int32(g)
	}
	lib.PlayableStudio = lib.playable(group, false)
	lib.PlayableLive = lib.playable(group, true)
	return lib, nil
}

// recordingGroups: same artist + normalized title + (duration within 4 s, or near-identical audio).
func (lib *Library) recordingGroups(keys []string) []int {
	group := make([]int, len(lib.Tracks))
	buckets := map[string][]int{}
	for i := range lib.Tracks {
		group[i] = i
		buckets[keys[i]] = append(buckets[keys[i]], i)
	}
	for _, members := range buckets {
		for j, i := range members {
			for _, k := range members[:j] {
				sameLen := math.Abs(lib.Tracks[i].Duration-lib.Tracks[k].Duration) <= 4
				if sameLen || lib.Cos(i, k) > 0.97 {
					group[i] = group[k]
					break
				}
			}
		}
	}
	return group
}

func (lib *Library) playable(group []int, allowLive bool) []bool {
	ok := make([]bool, len(lib.Tracks))
	for i, t := range lib.Tracks {
		kind := t.Kind
		if kind == "" {
			kind = "Album"
		}
		switch {
		case t.Duration < MinTrack || introRE.MatchString(t.Title):
		case kind == "Demo":
		case !allowLive && (kind == "Live" || liveRE.MatchString(t.Title+" | "+t.AlbumPath)):
		default:
			ok[i] = true
		}
	}
	// one representative per recording group: studio album first, then not a compilation,
	// then not an edition/reissue, then the earliest year
	best := map[int]int{}
	for i := range lib.Tracks {
		if !ok[i] {
			continue
		}
		g := group[i]
		if b, seen := best[g]; !seen || lib.rankLess(i, b) {
			best[g] = i
		}
	}
	keep := make([]bool, len(ok))
	for _, i := range best {
		keep[i] = true
	}
	return keep
}

// Better reports whether track i is the better copy of a recording than track j: from a studio album, not a
// compilation, not an edition or reissue, then the earlier year.
func (lib *Library) Better(i, j int) bool { return lib.rankLess(i, j) }

// IsIntro reports whether a track is an intro or interlude: too short, or titled so.
func IsIntro(t Track) bool { return t.Duration < MinTrack || introRE.MatchString(t.Title) }

var (
	rtLiveRE        = regexp.MustCompile(`\(live\b|\blive (at|in|from)\b|\blive\)`)
	rtCompilationRE = regexp.MustCompile(`\((compilation|split)\)|\bbest of\b|greatest hits|\banthology\b|\bthe very best\b`)
	rtDemoRE        = regexp.MustCompile(`\((demo|promo)\)`)
)

// ReleaseType is what a track's release is: live, compilation, demo, single, ep or album, from the album's name and
// the scanner's kind.
func ReleaseType(t Track) string {
	n := strings.ToLower(t.Album)
	switch {
	case t.Kind == "Live" || rtLiveRE.MatchString(n):
		return "live"
	case rtCompilationRE.MatchString(n):
		return "compilation"
	case t.Kind == "Demo" || rtDemoRE.MatchString(n):
		return "demo"
	case t.Kind == "Single" || strings.Contains(n, "(single)"):
		return "single"
	case t.Kind == "EP" || strings.Contains(n, "(ep)"):
		return "ep"
	}
	return "album"
}

func (lib *Library) rankLess(i, j int) bool {
	ri, rj := lib.rank(i), lib.rank(j)
	for k := range ri {
		if ri[k] != rj[k] {
			return ri[k] < rj[k]
		}
	}
	return false
}

func (lib *Library) rank(i int) [4]int {
	t := lib.Tracks[i]
	b := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	year := 9999
	if y, err := strconv.Atoi(t.Year); err == nil {
		year = y
	}
	return [4]int{b(t.Kind != "Album"), b(compilationRE.MatchString(t.AlbumPath)), b(editionRE.MatchString(t.AlbumPath)), year}
}

// TitleKey normalizes a title for song identity: version suffixes in brackets dropped,
// case folded, punctuation collapsed. Unicode-aware, so Cyrillic and Greek titles survive.
func TitleKey(t string) string {
	t = strings.ToLower(versionRE.ReplaceAllString(t, " "))
	return strings.TrimSpace(nonWordRE.ReplaceAllString(t, " "))
}

// TopStyles names the k most likely styles of a track, skipping duplicates of a name
// (Discogs has e.g. both Electronic---Industrial and Rock---Industrial).
func (lib *Library) TopStyles(i, k int) []string {
	return lib.topStyles(lib.StyleRaw[i*NStyles:(i+1)*NStyles], k)
}

// ArtistStyles names an artist's k most likely styles, averaged over its tracks.
func (lib *Library) ArtistStyles(a, k int) []string {
	acc := make([]float32, NStyles)
	for _, i := range lib.ByArtist[a] {
		row := lib.StyleRaw[int(i)*NStyles : (int(i)+1)*NStyles]
		for j := range acc {
			acc[j] += row[j]
		}
	}
	return lib.topStyles(acc, k)
}

func (lib *Library) topStyles(v []float32, k int) []string {
	idx := make([]int, len(v))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return v[idx[a]] > v[idx[b]] })
	var out []string
	seen := map[string]bool{}
	for _, j := range idx {
		if len(out) == k {
			break
		}
		if name := lib.Classes[j]; !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// ArtistIndex finds an artist by name, case-insensitively.
func (lib *Library) ArtistIndex(name string) (int, bool) {
	i, ok := lib.artistIdx[strings.ToLower(strings.TrimSpace(name))]
	return i, ok
}

// Vec is track i's embedding.
func (lib *Library) Vec(i int) []float32 { return lib.Emb[i*lib.Dim : (i+1)*lib.Dim] }

// Cos is the cosine between two tracks (embeddings are unit length).
func (lib *Library) Cos(i, j int) float32 { return Dot(lib.Vec(i), lib.Vec(j)) }

// Playable returns the mask for a station's live setting.
func (lib *Library) Playable(allowLive bool) []bool {
	if allowLive {
		return lib.PlayableLive
	}
	return lib.PlayableStudio
}

// FilePath maps a track's path onto musicRoot. It also takes the Windows catalog paths older analyzers sent
// (M:\Artist\Album\file.mp3).
func FilePath(musicRoot, catalogPath string) string {
	p := catalogPath
	if len(p) >= 2 && p[1] == ':' {
		p = p[2:]
	}
	p = strings.TrimLeft(strings.ReplaceAll(p, `\`, "/"), "/")
	return filepath.Join(musicRoot, filepath.FromSlash(p))
}

// Dot is the inner product of two equal-length vectors.
func Dot(a, b []float32) float32 {
	var s0, s1, s2, s3 float32
	n := len(a)
	b = b[:n]
	i := 0
	for ; i+4 <= n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	for ; i < n; i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

func normalize(v []float32) {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if s < 1e-18 {
		return
	}
	inv := float32(1 / math.Sqrt(s))
	for i := range v {
		v[i] *= inv
	}
}

// f16 decodes a little-endian IEEE 754 half-precision float.
func f16(b []byte) float32 {
	h := uint16(b[0]) | uint16(b[1])<<8
	sign := uint32(h>>15) << 31
	exp := uint32(h>>10) & 0x1f
	mant := uint32(h) & 0x3ff
	switch {
	case exp == 0 && mant == 0:
		return math.Float32frombits(sign)
	case exp == 0: // subnormal
		for mant&0x400 == 0 {
			mant <<= 1
			exp--
		}
		exp++
		mant &^= 0x400
	case exp == 0x1f:
		return math.Float32frombits(sign | 0xff<<23 | mant<<13)
	}
	return math.Float32frombits(sign | (exp+112)<<23 | mant<<13)
}
