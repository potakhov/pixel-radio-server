// Package radio is the recommender: per-station state rebuilt from the event log, an account
// layer shared by a user's stations, and the two-stage (artist, then track) pick tuned in phase 1.
// The station terms are a port of analyzer/station.py's Station.
package radio

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// Structure and cooldowns. The tunable weights are Params (params.go).
const (
	seedTopK       = 10 // per seed artist: mean of the top-k cosines to its tracks
	upTopK         = 3
	artistGap      = 4  // no artist repeat within this many picks
	albumGap       = 12 // no album repeat within this many picks
	fatigueWindow  = 20
	trackCooldown  = 72 * time.Hour // also applies to the same song from another release
	earlySkip      = 30.0           // seconds; a skip before this is a soft 👎
	earlySkipW     = 0.5
	historyHorizon = 90 * 24 * time.Hour
)

// ErrDry means every candidate is on cooldown or filtered out.
var ErrDry = errors.New("the station has run dry: every candidate is on cooldown")

// Why explains one pick (shown in the player's "why" panel and logged with the pick).
type Why struct {
	Bucket     string  `json:"bucket"` // seed | explore | wildcard
	Total      float32 `json:"total"`
	Seed       float32 `json:"seed"`
	Artist     float32 `json:"artist"`
	Style      float32 `json:"style"`
	Up         float32 `json:"up,omitempty"`
	Down       float32 `json:"down,omitempty"`
	User       float32 `json:"user,omitempty"`   // account 👍 profile
	Adjust     float64 `json:"adjust,omitempty"` // station + account artist adjustment
	ArtistRank int     `json:"artist_rank"`
	TrackRank  int     `json:"track_rank"`
	Song       float32 `json:"song,omitempty"`    // this song's own vote term
	Lean       float64 `json:"lean,omitempty"`    // artist adjustment from this station's votes
	Relaxed    bool    `json:"relaxed,omitempty"` // album/artist gaps were relaxed to find a pick
	Link       float32 `json:"link,omitempty"`    // listener-graph strength to the station (wild cards)
	Via        string  `json:"via,omitempty"`     // the seed or liked artist the link starts from
	Through    string  `json:"through,omitempty"` // the artist in between, for a two-step link
}

type pick struct {
	idx int
	at  time.Time
}

type artistCount struct{ plays, skips, earlySkips int }

// State is one station's recommender state. Not safe for concurrent use; Engine serializes.
type State struct {
	lib       *library.Library
	station   store.Station
	p         Params
	cols      *simCols // cached cosine columns of voted and fully played tracks (shared by a replay's variants)
	ownCols   bool     // cols is this state's own: drop columns no vote uses any more
	seeds     []int
	isSeed    []bool
	playable  []bool
	base      []float32 // seed/artist/style terms combined; static for a given library + seeds
	seedSim   []float32
	artistSim []float32
	styleSim  []float32

	votes       map[string]float32 // track ID -> +1 / -1 / -0.5 (latest wins)
	voteAt      map[string]string
	voteN       map[string]int // track ID -> the station's play count when the vote was cast (for fading)
	played      map[string]int // track ID -> play count at its latest full play (a weak 👍 unless voted)
	plays       int            // play_start events so far
	fadeAt      int            // the play count, in fadeStep steps, the vote terms were built at
	banned      map[int]bool   // artists
	bannedSongs map[int32]bool // song IDs (all releases of a song)
	songBanBy   map[int32]string
	adjust      map[int]float64 // artist -> -1..1
	picks       []pick
	counts      map[int]*artistCount

	voteDirty   bool
	linkDirty   bool
	up, down    []float32         // cached vote terms (sound neighbours)
	songVote    map[int32]float32 // song -> its latest vote on this station (any release)
	artistLean  map[int]float64   // artist -> adjustment from this station's net votes
	likedArtist map[int]bool      // artists with a 👍 on this station: always in the explore pool
	link        []float32         // per artist: listener-graph strength to the seeds and liked artists
	linkVia     []int             // per artist: the source artist of that link (-1: none)
	linkMid     []int             // per artist: the middle artist of a two-step link (-1: direct)
	acct        *Account          // the account the cached user term was computed for
	songPicks   map[int32]int     // per song: picks in the last SongFatigueDays (set by allowed)
	rng         *rand.Rand
}

// NewState builds a station's state against a library and replays its events, with production's weights.
func NewState(lib *library.Library, st store.Station, events []store.Event) (*State, error) {
	return newState(lib, st, events, DefaultParams())
}

func newState(lib *library.Library, st store.Station, events []store.Event, p Params) (*State, error) {
	s := &State{lib: lib, station: st, p: p, votes: map[string]float32{}, voteAt: map[string]string{},
		voteN: map[string]int{}, played: map[string]int{},
		banned: map[int]bool{}, bannedSongs: map[int32]bool{}, songBanBy: map[int32]string{},
		adjust: map[int]float64{}, counts: map[int]*artistCount{},
		rng: rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())), voteDirty: true,
		cols: newSimCols(), ownCols: true}
	for _, name := range st.Seeds {
		if a, ok := lib.ArtistIndex(name); ok {
			s.seeds = append(s.seeds, a)
		}
	}
	if len(s.seeds) == 0 {
		return nil, errors.New("none of the station's seed artists are in the library")
	}
	s.playable = lib.Playable(st.Knobs.Live)
	s.isSeed = make([]bool, len(lib.Tracks))
	for _, a := range s.seeds {
		for _, i := range lib.ByArtist[a] {
			s.isSeed[i] = true
		}
	}
	s.computeBase()
	for _, e := range events {
		s.Apply(e)
	}
	return s, nil
}

// AdjustDetail is the JSON detail of an artist_adjust event.
type AdjustDetail struct {
	Artist string  `json:"artist"`
	Value  float64 `json:"value"`
}

func (s *State) count(i int) *artistCount {
	a := int(s.lib.ArtistOf[i])
	c := s.counts[a]
	if c == nil {
		c = &artistCount{}
		s.counts[a] = c
	}
	return c
}

// Apply folds one event into the state.
func (s *State) Apply(e store.Event) {
	ts, _ := time.Parse(time.RFC3339Nano, e.TS)
	idx, known := s.lib.ByID[e.TrackID]
	switch e.Type {
	case "pick", "local_pick":
		// local_pick: a phone chose this from its own cache while offline; it holds the same cooldown
		if known {
			s.picks = append(s.picks, pick{idx, ts})
		}
	case "discard":
		// the player dropped a queued pick unplayed (a vote or a knob change asked for a fresh one): forget it,
		// so it holds no cooldown, gap or fatigue against a track that was never heard
		for k := len(s.picks) - 1; k >= 0; k-- {
			if known && s.picks[k].idx == idx {
				s.picks = append(s.picks[:k], s.picks[k+1:]...)
				break
			}
		}
	case "play_start":
		if known {
			s.count(idx).plays++
			s.plays++
		}
	case "play_end":
		if known {
			s.played[e.TrackID] = s.plays
			if _, voted := s.votes[e.TrackID]; !voted && s.p.WPlayed > 0 {
				s.voteDirty = true
			}
		}
	case "up":
		s.setVote(e.TrackID, 1, e.TS)
	case "love":
		// 👍👍: a 👍 at double weight everywhere a 👍 counts (song, sound, artist lean)
		s.setVote(e.TrackID, LoveVote, e.TS)
	case "down":
		s.setVote(e.TrackID, -1, e.TS)
	case "unvote":
		if _, ok := s.votes[e.TrackID]; ok {
			delete(s.votes, e.TrackID)
			delete(s.voteAt, e.TrackID)
			delete(s.voteN, e.TrackID)
			s.voteDirty = true
		}
	case "skip":
		if !known {
			return
		}
		c := s.count(idx)
		c.skips++
		// an early skip is a soft 👎, unless the track already carries an explicit vote
		if e.Pos != nil && *e.Pos < earlySkip {
			c.earlySkips++
			if _, voted := s.votes[e.TrackID]; !voted {
				s.setVote(e.TrackID, -earlySkipW, e.TS)
			}
		}
	case "ban_artist", "unban_artist":
		if a, ok := s.lib.ArtistIndex(e.Detail); ok {
			if e.Type == "ban_artist" {
				s.banned[a] = true
			} else {
				delete(s.banned, a)
			}
		}
	case "ban_song", "unban_song":
		if !known {
			return
		}
		song := s.lib.Song[idx]
		if e.Type == "ban_song" {
			s.bannedSongs[song] = true
			s.songBanBy[song] = e.TrackID
		} else {
			delete(s.bannedSongs, song)
			delete(s.songBanBy, song)
		}
	case "artist_adjust":
		var d AdjustDetail
		if json.Unmarshal([]byte(e.Detail), &d) != nil {
			return
		}
		if a, ok := s.lib.ArtistIndex(d.Artist); ok {
			if v := clampAdj(d.Value); v == 0 {
				delete(s.adjust, a)
			} else {
				s.adjust[a] = v
			}
		}
	}
}

func clampAdj(v float64) float64 { return math.Max(-1, math.Min(1, v)) }

func (s *State) setVote(id string, v float32, ts string) {
	if _, ok := s.lib.ByID[id]; !ok {
		return
	}
	s.votes[id] = v
	s.voteAt[id] = ts
	s.voteN[id] = s.plays
	s.voteDirty = true
}

// LoveVote is the weight of a 👍👍 ("love" event): twice a 👍.
const LoveVote = 2

// Vote reports the current vote on a track: 2 (👍👍), 1, -1, -0.5 (early skip) or 0.
func (s *State) Vote(id string) float32 { return s.votes[id] }

// Banned lists the station's banned artists.
func (s *State) Banned() []string {
	out := []string{}
	for a := range s.banned {
		out = append(out, s.lib.Artists[a])
	}
	sort.Strings(out)
	return out
}

func (s *State) computeBase() {
	lib := s.lib
	n, d := len(lib.Tracks), lib.Dim
	s.seedSim = make([]float32, n)
	s.artistSim = make([]float32, n)
	s.styleSim = make([]float32, n)

	// seed term: for each seed artist, mean of the top-10 cosines to its playable tracks; max over seeds.
	// This keeps a multi-artist station multi-modal instead of averaging the seeds into one blur.
	seedTracks := make([][]int32, len(s.seeds))
	for k, a := range s.seeds {
		for _, i := range lib.ByArtist[a] {
			if s.playable[i] {
				seedTracks[k] = append(seedTracks[k], i)
			}
		}
	}
	parallel(n, func(lo, hi int) {
		top := make([]float32, 0, seedTopK)
		for t := lo; t < hi; t++ {
			vt := lib.Vec(t)
			best := float32(-2)
			for _, st := range seedTracks {
				if len(st) == 0 {
					continue
				}
				top = top[:0]
				for _, i := range st {
					top = pushTop(top, library.Dot(vt, lib.Vec(int(i))), seedTopK)
				}
				if m := mean(top); m > best {
					best = m
				}
			}
			s.seedSim[t] = best
		}
	})

	// artist term: max cosine between the track's artist centroid and the seed artists' centroids
	aSim := make([]float32, len(lib.Artists))
	for a := range lib.Artists {
		best := float32(-2)
		ca := lib.Centroids[a*d : (a+1)*d]
		for _, sa := range s.seeds {
			if c := library.Dot(ca, lib.Centroids[sa*d:(sa+1)*d]); c > best {
				best = c
			}
		}
		aSim[a] = best
	}

	// style term: cosine to the seeds' sqrt-style profile (keeps ambient interludes out)
	prof := make([]float32, library.NStyles)
	for i := range n {
		if s.isSeed[i] && s.playable[i] {
			row := lib.StyleRaw[i*library.NStyles : (i+1)*library.NStyles]
			for k := range prof {
				prof[k] += row[k]
			}
		}
	}
	unit(prof)

	for t := range n {
		s.artistSim[t] = aSim[lib.ArtistOf[t]]
		s.styleSim[t] = library.Dot(lib.StyleNorm[t*library.NStyles:(t+1)*library.NStyles], prof)
	}
	s.combineBase()
}

// combineBase weighs the three seed-similarity terms into the base score.
func (s *State) combineBase() {
	s.base = make([]float32, len(s.seedSim))
	ws, wa, wt := float32(s.p.WSeed), float32(s.p.WArtist), float32(s.p.WStyle)
	for t := range s.base {
		s.base[t] = ws*s.seedSim[t] + wa*s.artistSim[t] + wt*s.styleSim[t]
	}
}

// adventure and seedShare are the station's knobs, unless a replay overrides them.
func (s *State) adventure() float64 {
	if s.p.Adventure != nil {
		return *s.p.Adventure
	}
	return s.station.Knobs.Adventure
}

func (s *State) seedShare() float64 {
	if s.p.SeedShare != nil {
		return *s.p.SeedShare
	}
	return s.station.Knobs.SeedShare
}

func (s *State) refresh(acct *Account) {
	if acct != s.acct {
		s.acct = acct
		s.linkDirty = true
	}
	if s.voteDirty {
		s.linkDirty = true
	}
	if now := s.plays - s.plays%fadeStep; s.p.VoteHalfLife > 0 && now != s.fadeAt {
		s.fadeAt = now
		s.voteDirty = true // the votes have faded a step: rebuild the vote terms (the links don't fade)
	}
	defer func() {
		if s.linkDirty {
			s.computeLinks()
			s.linkDirty = false
		}
	}()
	if !s.voteDirty {
		return
	}
	s.voteDirty = false
	lib := s.lib
	n := len(lib.Tracks)
	var ups, downs []int
	var upW, downW []float32
	s.likedArtist = map[int]bool{}
	s.songVote, s.artistLean = map[int32]float32{}, map[int]float64{}
	songAt := map[int32]string{}
	net := map[int]float32{}
	// in track order: map order would make the float sums differ from one rebuild to the next
	voted := make([]int, 0, len(s.votes))
	for id := range s.votes {
		voted = append(voted, lib.ByID[id])
	}
	sort.Ints(voted)
	for _, i := range voted {
		id := lib.Tracks[i].ID
		v := s.votes[id]
		a := int(lib.ArtistOf[i])
		f := s.p.fade(s.voteN[id], s.plays)
		if v > 0 {
			ups, upW = append(ups, i), append(upW, v*f)
			s.likedArtist[a] = true
		} else {
			downs, downW = append(downs, i), append(downW, -v*f)
		}
		net[a] += v * f
		// a song voted on two releases takes the newer vote
		if song := lib.Song[i]; songAt[song] <= s.voteAt[id] {
			s.songVote[song], songAt[song] = v, s.voteAt[id]
		}
	}
	for a, v := range net {
		if l := s.p.lean(v); l != 0 {
			s.artistLean[a] = l
		}
	}
	if s.p.WPlayed > 0 {
		// full plays without a vote: weak 👍 in the sound term only. They fade out completely, and only the
		// latest maxPlayed count.
		type fullPlay struct{ i, at int }
		var fp []fullPlay
		for id, at := range s.played {
			if _, voted := s.votes[id]; !voted && s.p.fadeTo(at, s.plays, 0) >= 0.05 {
				fp = append(fp, fullPlay{lib.ByID[id], at})
			}
		}
		sort.Slice(fp, func(a, b int) bool { return fp[a].at > fp[b].at || fp[a].at == fp[b].at && fp[a].i < fp[b].i })
		fp = fp[:min(len(fp), maxPlayed)]
		sort.Slice(fp, func(a, b int) bool { return fp[a].i < fp[b].i })
		for _, f := range fp {
			ups, upW = append(ups, f.i), append(upW, float32(s.p.WPlayed)*s.p.fadeTo(f.at, s.plays, 0))
		}
	}
	s.up = topKMeanKernel(lib, ups, upW, upTopK, s.p.UpFloor, s.cols, float32(s.p.UpSelf))
	if s.ownCols {
		s.cols.keep(ups, downs)
	}
	s.down = nil
	if len(downs) > 0 {
		s.down = make([]float32, n)
		cos := s.cols.fn(lib, downs)
		floor := s.p.DownFloor
		parallel(n, func(lo, hi int) {
			for t := lo; t < hi; t++ {
				best := float32(0)
				for k, w := range downW {
					if c := w * kernel(cos(t, k), floor); c > best {
						best = c
					}
				}
				s.down[t] = best
			}
		})
	}
}

// computeLinks scores every artist by its strongest listener-graph path from a source: the seeds (1.0) and
// artists the user liked here or on any station (WildLiked). One step: source·w. Two steps: source·w1·w2·WildHop2.
func (s *State) computeLinks() {
	lib := s.lib
	n := len(lib.Artists)
	s.link, s.linkVia, s.linkMid = make([]float32, n), make([]int, n), make([]int, n)
	for a := range s.linkVia {
		s.linkVia[a], s.linkMid[a] = -1, -1
	}
	if lib.Graph == nil {
		return
	}
	src := map[int]float32{}
	for _, a := range s.seeds {
		src[a] = 1
	}
	addLiked := func(i int) {
		a := int(lib.ArtistOf[i])
		if src[a] < float32(s.p.WildLiked) {
			src[a] = float32(s.p.WildLiked)
		}
	}
	for id, v := range s.votes {
		if v > 0 {
			addLiked(lib.ByID[id])
		}
	}
	if s.acct != nil {
		for i := range s.acct.Liked {
			addLiked(i)
		}
	}
	for a, sw := range src {
		for _, e1 := range lib.Graph.Out[a] {
			if v := sw * e1.W; v > s.link[e1.To] {
				s.link[e1.To], s.linkVia[e1.To], s.linkMid[e1.To] = v, a, -1
			}
			for _, e2 := range lib.Graph.Out[e1.To] {
				if e2.To == a {
					continue
				}
				if v := sw * e1.W * e2.W * float32(s.p.WildHop2); v > s.link[e2.To] {
					s.link[e2.To], s.linkVia[e2.To], s.linkMid[e2.To] = v, a, e1.To
				}
			}
		}
	}
}

// topKMean: per track, the mean of its top-k cosines to the given tracks (nil when there are none).
func topKMean(lib *library.Library, idx []int, k int) []float32 {
	return topKMeanKernel(lib, idx, nil, k, 0, nil, 1)
}

// topKMeanKernel is topKMean over w·kernel(cosine, floor) (w nil: all 1); cols, when set, caches the
// cosine columns. A track's match to itself (its own song, any release) counts `self` times (0: left out).
func topKMeanKernel(lib *library.Library, idx []int, w []float32, k int, floor float64, cols *simCols, self float32) []float32 {
	if len(idx) == 0 {
		return nil
	}
	n := len(lib.Tracks)
	out := make([]float32, n)
	cos := cols.fn(lib, idx)
	parallel(n, func(lo, hi int) {
		top := make([]float32, 0, k)
		for t := lo; t < hi; t++ {
			top = top[:0]
			for u := range idx {
				c := kernel(cos(t, u), floor)
				if w != nil {
					c *= w[u]
				}
				if self != 1 && lib.Song[idx[u]] == lib.Song[t] {
					if self == 0 {
						continue
					}
					c *= self
				}
				top = pushTop(top, c, k)
			}
			out[t] = mean(top)
		}
	})
	return out
}

// simCols caches every track's cosine to a voted track, one column per voted track. The vote terms are rebuilt
// after every vote and full play (and, in a replay, for every variant); the columns make that a lookup.
type simCols struct{ col map[int][]float32 }

// keep drops the columns of tracks in neither list (votes withdrawn, full plays faded out).
func (c *simCols) keep(a, b []int) {
	if len(c.col) <= len(a)+len(b) {
		return
	}
	used := map[int]bool{}
	for _, i := range a {
		used[i] = true
	}
	for _, i := range b {
		used[i] = true
	}
	for i := range c.col {
		if !used[i] {
			delete(c.col, i)
		}
	}
}

func newSimCols() *simCols { return &simCols{col: map[int][]float32{}} }

// fn returns cos(t, k): track t against idx[k]. Columns are filled before it returns, so the function is
// safe to call from parallel workers.
func (c *simCols) fn(lib *library.Library, idx []int) func(t, k int) float32 {
	if c == nil {
		return func(t, k int) float32 { return lib.Cos(t, idx[k]) }
	}
	cols := make([][]float32, len(idx))
	for k, i := range idx {
		col, ok := c.col[i]
		if !ok {
			col = make([]float32, len(lib.Tracks))
			parallel(len(col), func(lo, hi int) {
				for t := lo; t < hi; t++ {
					col[t] = lib.Cos(t, i)
				}
			})
			c.col[i] = col
		}
		cols[k] = col
	}
	return func(t, k int) float32 { return cols[k][t] }
}

// adj is the combined station + account adjustment for an artist plus the lean from this station's
// votes, clamped to -1..1.
func (s *State) adj(a int) float64 {
	return clampAdj(s.explicitAdj(a) + s.artistLean[a])
}

// explicitAdj is what the user set: station + account adjustment, clamped.
func (s *State) explicitAdj(a int) float64 {
	v := s.adjust[a]
	if s.acct != nil {
		v += s.acct.Adjust[a]
	}
	return clampAdj(v)
}

// songTerm is the song's own vote: heavy, and on that song (every release) only.
func (s *State) songTerm(t int) float32 {
	v := s.songVote[s.lib.Song[t]]
	switch {
	case v > 0:
		return float32(s.p.WSongUp) * v
	case v < 0:
		return float32(s.p.WSongDown) * v
	}
	return 0
}

func (s *State) total(t int) float32 {
	v := s.base[t] + s.songTerm(t)
	if s.up != nil {
		v += float32(s.p.WUp) * s.up[t]
	}
	if s.down != nil {
		v -= float32(s.p.WDown) * s.down[t]
	}
	if s.acct != nil && s.acct.up != nil {
		v += float32(s.p.WUser) * s.acct.up[t]
	}
	if a := s.adj(int(s.lib.ArtistOf[t])); a != 0 {
		v += float32(s.p.WAdj * a)
	}
	return v
}

// excluded: filtered by playability or a ban (station or account), regardless of cooldowns.
func (s *State) excluded(i int) bool {
	lib := s.lib
	a, song := int(lib.ArtistOf[i]), lib.Song[i]
	if !s.playable[i] || s.banned[a] || s.bannedSongs[song] {
		return true
	}
	return s.acct != nil && (s.acct.BannedArtists[a] || s.acct.BannedSongs[song])
}

func (s *State) allowed(now time.Time, relax bool) []bool {
	lib := s.lib
	recentSongs := map[int32]bool{}
	s.songPicks = map[int32]int{}
	songWindow := time.Duration(s.p.SongFatigueDays * float64(24*time.Hour))
	for _, p := range s.picks {
		if now.Sub(p.at) < trackCooldown {
			recentSongs[lib.Song[p.idx]] = true
		}
		if now.Sub(p.at) < songWindow {
			s.songPicks[lib.Song[p.idx]]++
		}
	}
	gapArtists := map[int32]bool{}
	gapAlbums := map[int32]bool{}
	if !relax {
		for k := len(s.picks) - 1; k >= 0 && k >= len(s.picks)-albumGap; k-- {
			i := s.picks[k].idx
			gapAlbums[lib.Album[i]] = true
			if k >= len(s.picks)-artistGap {
				gapArtists[lib.ArtistOf[i]] = true
			}
		}
	}
	ok := make([]bool, len(lib.Tracks))
	for i := range ok {
		ok[i] = !s.excluded(i) && !recentSongs[lib.Song[i]] && !gapArtists[lib.ArtistOf[i]] && !gapAlbums[lib.Album[i]]
	}
	return ok
}

func (s *State) recentPlays(a int) int {
	c := 0
	for k := len(s.picks) - 1; k >= 0 && k >= len(s.picks)-fatigueWindow; k-- {
		if int(s.lib.ArtistOf[s.picks[k].idx]) == a {
			c++
		}
	}
	return c
}

func (s *State) fatigue(a int) float64 { return math.Pow(s.p.Fatigue, float64(s.recentPlays(a))) }

type candArtist struct {
	a      int
	score  float32 // mean of the 3 best full scores (votes, account, adjustments included)
	base   float32 // the same over the vote-free base score: similarity to the seeds only
	tracks []int
}

// Next picks one track and records it in the state's history (the caller persists the event).
func (s *State) Next(now time.Time, acct *Account) (int, Why, error) {
	s.refresh(acct)
	order := s.bucketOrder(s.rng.Float64())
	for _, relax := range []bool{false, true} {
		d := s.newDraws(now, relax)
		for _, kind := range order {
			b := d.get(kind)
			if b.empty() {
				continue
			}
			k := sample(s.rng, b.w)
			tracks := b.cands[k].tracks
			idx := tracks[sample(s.rng, s.trackWeights(tracks))]
			why := s.whyFor(b, k, idx)
			why.Relaxed = relax
			s.picks = append(s.picks, pick{idx, now})
			return idx, why, nil
		}
	}
	return 0, Why{}, ErrDry
}

// The buckets a pick tries, in order, by the branch its first random draw lands in: seed (SeedShare), wild
// card (a share of the rest that grows with adventure), else explore. An empty bucket falls through.
var (
	seedOrder    = []string{"seed", "explore"}
	wildOrder    = []string{"wildcard", "explore", "seed"}
	exploreOrder = []string{"explore", "seed"}
)

// wildShare is the chance that a pick goes to the wild-card bucket.
func (s *State) wildShare() float64 {
	return (1 - s.seedShare()) * (s.p.WildMin + (s.p.WildMax-s.p.WildMin)*s.adventure())
}

func (s *State) bucketOrder(r float64) []string {
	ss := s.seedShare()
	switch {
	case r < ss:
		return seedOrder
	case r < ss+s.wildShare():
		return wildOrder
	}
	return exploreOrder
}

// PickProbs is every track's chance to be the next pick: the same lottery Next draws from, summed over its
// branches. The replay reads it; nothing is recorded.
func (s *State) PickProbs(now time.Time, acct *Account) []float64 {
	s.refresh(acct)
	prob := make([]float64, len(s.lib.Tracks))
	ss, ws := s.seedShare(), s.wildShare()
	branches := []struct {
		p     float64
		order []string
	}{{ss, seedOrder}, {ws, wildOrder}, {1 - ss - ws, exploreOrder}}
	for _, relax := range []bool{false, true} {
		d := s.newDraws(now, relax)
		if d.get("seed").empty() && d.get("explore").empty() { // wild cards are explore candidates too
			continue
		}
		for _, br := range branches {
			if br.p <= 0 {
				continue
			}
			for _, kind := range br.order {
				if b := d.get(kind); !b.empty() {
					s.spread(b, br.p, prob)
					break
				}
			}
		}
		return prob
	}
	return prob
}

// spread adds a bucket's lottery, reached with probability p, to the per-track probabilities.
func (s *State) spread(b *draw, p float64, prob []float64) {
	aw := normalized(b.w)
	for k, c := range b.cands {
		if aw[k] == 0 {
			continue
		}
		for j, t := range normalized(s.trackWeights(c.tracks)) {
			prob[c.tracks[j]] += p * aw[k] * t
		}
	}
}

// normalized scales weights to sum to 1, uniform when they can't (as sample does).
func normalized(w []float64) []float64 {
	var sum float64
	for _, x := range w {
		sum += x
	}
	out := make([]float64, len(w))
	for i, x := range w {
		if sum <= 0 || math.IsNaN(sum) {
			out[i] = 1 / float64(len(w))
		} else {
			out[i] = x / sum
		}
	}
	return out
}

// draw is one bucket's artist lottery: the candidates and their (unnormalized) weights.
type draw struct {
	kind  string // seed | explore | wildcard
	cands []candArtist
	w     []float64
}

func (b *draw) empty() bool { return b == nil || len(b.cands) == 0 }

// draws builds the buckets' lotteries for one moment lazily: a seed pick never pays for scoring every
// artist, and the explore candidates are scored once for both the explore and the wild-card bucket.
type draws struct {
	s         *State
	ok        []bool
	built     map[string]*draw
	explore   []candArtist
	haveCands bool
}

func (s *State) newDraws(now time.Time, relax bool) *draws {
	return &draws{s: s, ok: s.allowed(now, relax), built: map[string]*draw{}}
}

func (d *draws) exploreCands() []candArtist {
	if !d.haveCands {
		d.explore, d.haveCands = d.s.candidates(d.ok, false), true
	}
	return d.explore
}

func (d *draws) get(kind string) *draw {
	if b, ok := d.built[kind]; ok {
		return b
	}
	s := d.s
	b := &draw{kind: kind}
	switch kind {
	case "seed":
		b.cands = s.candidates(d.ok, true)
		for _, c := range b.cands { // seeds are equals: uniform, modulated by fatigue and adjustments
			b.w = append(b.w, s.fatigue(c.a)*math.Pow(2, s.p.SeedAdj*s.adj(c.a)))
		}
	case "explore":
		b.cands = s.explorePool(append([]candArtist(nil), d.exploreCands()...), s.adventure())
		if len(b.cands) > 0 {
			tau := s.p.ExploreTauMin + s.p.ExploreTauSpan*s.adventure()
			top := float64(b.cands[0].score)
			for _, c := range b.cands {
				b.w = append(b.w, math.Exp((float64(c.score)-top)/tau)*s.fatigue(c.a))
			}
		}
	case "wildcard":
		b.cands = s.wildCandidates(d.exploreCands(), s.adventure())
		if len(b.cands) > 0 {
			top := float64(b.cands[0].score)
			for _, c := range b.cands {
				top = math.Max(top, float64(c.score))
			}
			for _, c := range b.cands {
				// linear in the link and held back hard once played: a wild card is a surprise, and on the owner's
				// station squared links with normal fatigue let one strongly linked artist take most of them
				b.w = append(b.w, float64(s.link[c.a])*math.Exp((float64(c.score)-top)/s.p.WildTau)*
					math.Pow(s.p.WildFatigue, float64(s.recentPlays(c.a))))
			}
		}
	}
	d.built[kind] = b
	return b
}

// artistScore is the mean of the artist's three best totals among the allowed tracks.
func (s *State) artistScore(a int, ok func(int) bool) (float32, []int) {
	score, _, tracks := s.artistScores(a, ok)
	return score, tracks
}

// artistScores: the mean of the artist's three best full scores and of its three best base scores.
func (s *State) artistScores(a int, ok func(int) bool) (float32, float32, []int) {
	var tracks []int
	var best, bestBase [3]float32
	nb := 0
	keep := func(top *[3]float32, n int, v float32) {
		if n < 3 {
			top[n] = v
			return
		}
		m := 0
		for k := 1; k < 3; k++ {
			if top[k] < top[m] {
				m = k
			}
		}
		if v > top[m] {
			top[m] = v
		}
	}
	for _, i := range s.lib.ByArtist[a] {
		if !ok(int(i)) {
			continue
		}
		tracks = append(tracks, int(i))
		keep(&best, nb, s.total(int(i)))
		keep(&bestBase, nb, s.base[i])
		if nb < 3 {
			nb++
		}
	}
	return mean(best[:nb]), mean(bestBase[:nb]), tracks
}

func (s *State) candidates(ok []bool, seedBucket bool) []candArtist {
	var out []candArtist
	allowed := func(i int) bool { return ok[i] }
	consider := func(a int) {
		if score, base, tracks := s.artistScores(a, allowed); len(tracks) > 0 {
			out = append(out, candArtist{a, score, base, tracks})
		}
	}
	if seedBucket {
		for _, a := range s.seeds {
			consider(a)
		}
	} else {
		seed := map[int]bool{}
		for _, a := range s.seeds {
			seed[a] = true
		}
		for a := range s.lib.Artists {
			if !seed[a] {
				consider(a)
			}
		}
	}
	return out
}

// explorePool picks the explore candidates eligible for a pick, sorted by full score. Membership is
// decided by similarity to the seeds (the vote-free base score): every artist within a margin of the best
// (0.08 + 0.18*adventure), plus every artist liked on this station, at least ExploreMinPool. Likes then
// reorder the pool through the full score, but don't shrink it: measured on "Doom and Gloom" (2026-11-06,
// 9 likes) a margin on the full score let the liked artists stretch the range and cut the pool to ~27; by base
// score it is ~69, and 300 explore picks reach 58 distinct artists (the old fixed top-24 reached 27).
// It sorts cands in place.
func (s *State) explorePool(cands []candArtist, adventure float64) []candArtist {
	if len(cands) == 0 {
		return nil
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	bestBase := cands[0].base
	for _, c := range cands {
		bestBase = max(bestBase, c.base)
	}
	cut := bestBase - float32(s.p.ExploreMarginMin+s.p.ExploreMarginSpan*adventure)
	var pool []candArtist
	for _, c := range cands {
		if c.base >= cut || s.likedArtist[c.a] {
			pool = append(pool, c)
		}
	}
	if len(pool) < s.p.ExploreMinPool { // a sparse neighbourhood: fall back to the best by full score
		pool = cands[:min(len(cands), s.p.ExploreMinPool)]
	}
	return pool
}

// wildCandidates: linked artists among the explore candidates that the sound-based pool would not reach.
func (s *State) wildCandidates(explore []candArtist, adventure float64) []candArtist {
	if s.lib.Graph == nil || len(explore) == 0 {
		return nil
	}
	inPool := map[int]bool{}
	for _, c := range s.explorePool(append([]candArtist(nil), explore...), adventure) {
		inPool[c.a] = true
	}
	var out []candArtist
	for _, c := range explore {
		if !inPool[c.a] && float64(s.link[c.a]) >= s.p.WildFloor {
			out = append(out, c)
		}
	}
	return out
}

// trackWeights are the odds of an artist's allowed tracks: a softmax over their totals, times the song fatigue
// (allowed must have run for the same moment).
func (s *State) trackWeights(tracks []int) []float64 {
	tw := make([]float64, len(tracks))
	best := float32(-math.MaxFloat32)
	for _, i := range tracks {
		best = max(best, s.total(i))
	}
	for j, i := range tracks {
		tw[j] = math.Exp(float64(s.total(i)-best) / s.p.TrackTau)
		if f := s.p.SongFatigue; f > 0 && f < 1 {
			tw[j] *= math.Pow(f, float64(s.songPicks[s.lib.Song[i]]))
		}
	}
	return tw
}

// whyFor explains a pick drawn from bucket b: artist k of its lottery, track idx.
func (s *State) whyFor(b *draw, k, idx int) Why {
	rank := 1
	for _, i := range b.cands[k].tracks {
		if s.total(i) > s.total(idx) {
			rank++
		}
	}
	why := s.why(idx, b.kind == "seed", k+1, rank)
	if b.kind == "wildcard" {
		a := b.cands[k].a
		why.Bucket = "wildcard"
		why.Link = s.link[a]
		if v := s.linkVia[a]; v >= 0 {
			why.Via = s.lib.Artists[v]
		}
		if m := s.linkMid[a]; m >= 0 {
			why.Through = s.lib.Artists[m]
		}
	}
	return why
}

func (s *State) why(idx int, seedBucket bool, artistRank, trackRank int) Why {
	a := int(s.lib.ArtistOf[idx])
	why := Why{Bucket: "explore", Total: s.total(idx), Seed: s.seedSim[idx], Artist: s.artistSim[idx],
		Style: s.styleSim[idx], ArtistRank: artistRank, TrackRank: trackRank, Adjust: s.explicitAdj(a),
		Song: s.songTerm(idx), Lean: s.artistLean[a]}
	if seedBucket {
		why.Bucket = "seed"
	}
	if s.up != nil {
		why.Up = s.up[idx]
	}
	if s.down != nil {
		why.Down = s.down[idx]
	}
	if s.acct != nil && s.acct.up != nil {
		why.User = s.acct.up[idx]
	}
	return why
}

// ---------------------------------------------------------------- insight (tuning page)

// ArtistInsight is one row of a station's artist table.
type ArtistInsight struct {
	Name       string   `json:"name"`
	Seed       bool     `json:"seed"`
	Score      float32  `json:"score"`      // mean of the artist's 3 best track totals, ignoring cooldowns
	Similarity float32  `json:"similarity"` // artist-centroid cosine to the nearest seed
	Playable   int      `json:"playable"`   // tracks the station may play (filters and bans applied)
	Plays      int      `json:"plays"`
	Skips      int      `json:"skips"`
	EarlySkips int      `json:"early_skips"`
	Ups        int      `json:"ups"`
	Downs      int      `json:"downs"`
	Recent     int      `json:"recent"` // plays in the fatigue window
	Link       float32  `json:"link"`   // listener-graph strength to the seeds / liked artists (0: none)
	LinkVia    string   `json:"link_via,omitempty"`
	Adjust     float64  `json:"adjust"` // station adjustment
	AcctAdjust float64  `json:"account_adjust"`
	Lean       float64  `json:"lean"` // adjustment from this station's votes on the artist
	Banned     bool     `json:"banned"`
	AcctBanned bool     `json:"account_banned"`
	TopStyles  []string `json:"styles"`
}

// VoteInsight is one voted track.
type VoteInsight struct {
	Track TrackRef `json:"track"`
	Vote  float32  `json:"vote"`
	At    string   `json:"at"`
}

// TrackRef identifies a track for display.
type TrackRef struct {
	ID     string `json:"track_id"`
	Artist string `json:"artist"`
	Title  string `json:"title"`
	Album  string `json:"album"`
	Year   string `json:"year"`
}

func ref(lib *library.Library, i int) TrackRef {
	t := lib.Tracks[i]
	return TrackRef{t.ID, t.Artist, t.Title, t.Album, t.Year}
}

// Insight is the station's scoring state, for the tuning page.
type Insight struct {
	Artists       []ArtistInsight `json:"artists"`
	Votes         []VoteInsight   `json:"votes"`
	BannedSongs   []TrackRef      `json:"banned_songs"`
	BannedArtists []string        `json:"banned_artists"`
}

// Insight snapshots the station's state.
func (s *State) Insight(acct *Account) Insight {
	s.refresh(acct)
	lib := s.lib
	in := Insight{Artists: []ArtistInsight{}, Votes: []VoteInsight{}, BannedSongs: []TrackRef{}, BannedArtists: s.Banned()}
	seed := map[int]bool{}
	for _, a := range s.seeds {
		seed[a] = true
	}
	ups, downs := map[int]int{}, map[int]int{}
	for id, v := range s.votes {
		i := lib.ByID[id]
		a := int(lib.ArtistOf[i])
		switch {
		case v > 0:
			ups[a]++
		case v <= -1:
			downs[a]++
		}
		in.Votes = append(in.Votes, VoteInsight{ref(lib, i), v, s.voteAt[id]})
	}
	sort.Slice(in.Votes, func(i, j int) bool { return in.Votes[i].At > in.Votes[j].At })
	for song, id := range s.songBanBy {
		if s.bannedSongs[song] {
			in.BannedSongs = append(in.BannedSongs, ref(lib, lib.ByID[id]))
		}
	}
	sort.Slice(in.BannedSongs, func(i, j int) bool { return in.BannedSongs[i].Artist < in.BannedSongs[j].Artist })

	// scores ignore bans too, so a banned artist still shows where it would rank
	open := func(i int) bool { return s.playable[i] }
	for a, name := range lib.Artists {
		score, tracks := s.artistScore(a, open)
		playable := 0
		for _, i := range tracks {
			if !s.excluded(i) {
				playable++
			}
		}
		c := s.counts[a]
		if c == nil {
			c = &artistCount{}
		}
		row := ArtistInsight{Name: name, Seed: seed[a], Score: score, Playable: playable,
			Plays: c.plays, Skips: c.skips, EarlySkips: c.earlySkips, Ups: ups[a], Downs: downs[a], Recent: s.recentPlays(a),
			Adjust: s.adjust[a], Lean: s.artistLean[a], Banned: s.banned[a], TopStyles: lib.ArtistStyles(a, 3)}
		if len(lib.ByArtist[a]) > 0 {
			row.Similarity = s.artistSim[lib.ByArtist[a][0]]
		}
		if acct != nil {
			row.AcctAdjust, row.AcctBanned = acct.Adjust[a], acct.BannedArtists[a]
		}
		if s.link != nil && !seed[a] && s.link[a] > 0 {
			row.Link = s.link[a]
			if v := s.linkVia[a]; v >= 0 {
				row.LinkVia = lib.Artists[v]
			}
			if m := s.linkMid[a]; m >= 0 {
				row.LinkVia += " → " + lib.Artists[m]
			}
		}
		in.Artists = append(in.Artists, row)
	}
	sort.Slice(in.Artists, func(i, j int) bool { return in.Artists[i].Score > in.Artists[j].Score })
	return in
}

// ---------------------------------------------------------------- helpers

func sample(rng *rand.Rand, w []float64) int {
	var sum float64
	for _, x := range w {
		sum += x
	}
	if sum <= 0 || math.IsNaN(sum) {
		return rng.IntN(len(w))
	}
	r := rng.Float64() * sum
	for i, x := range w {
		r -= x
		if r <= 0 {
			return i
		}
	}
	return len(w) - 1
}

// pushTop keeps the k largest values seen (unordered).
func pushTop(top []float32, v float32, k int) []float32 {
	if len(top) < k {
		return append(top, v)
	}
	m := 0
	for i := 1; i < len(top); i++ {
		if top[i] < top[m] {
			m = i
		}
	}
	if v > top[m] {
		top[m] = v
	}
	return top
}

func mean(v []float32) float32 {
	if len(v) == 0 {
		return 0
	}
	var s float32
	for _, x := range v {
		s += x
	}
	return s / float32(len(v))
}

func unit(v []float32) {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if s == 0 {
		return
	}
	inv := float32(1 / math.Sqrt(s))
	for i := range v {
		v[i] *= inv
	}
}

func parallel(n int, fn func(lo, hi int)) {
	workers := min(runtime.GOMAXPROCS(0), n)
	if workers <= 1 {
		fn(0, n)
		return
	}
	var wg sync.WaitGroup
	chunk := (n + workers - 1) / workers
	for lo := 0; lo < n; lo += chunk {
		hi := min(lo+chunk, n)
		wg.Go(func() { fn(lo, hi) })
	}
	wg.Wait()
}
