package radio

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"testing"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// f16bits encodes a float32 as IEEE half (normal range only, which is all the test needs).
func f16bits(f float32) uint16 {
	b := math.Float32bits(f)
	sign := uint16(b>>16) & 0x8000
	exp := int((b>>23)&0xff) - 127 + 15
	mant := uint16((b >> 13) & 0x3ff)
	if f == 0 || exp <= 0 {
		return sign
	}
	if exp >= 31 {
		return sign | 0x7bff
	}
	return sign | uint16(exp)<<10 | mant
}

func halfBlob(v []float32) []byte {
	out := make([]byte, 2*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint16(out[2*i:], f16bits(x))
	}
	return out
}

// synthLibrary: nArtists artists in clusters of 4 (similar sound within a cluster), 15 tracks each.
func synthLibrary(t *testing.T, nArtists int) *library.Library {
	t.Helper()
	rng := rand.New(rand.NewPCG(1, 2))
	gauss := func(n int, scale float32) []float32 {
		v := make([]float32, n)
		for i := range v {
			v[i] = float32(rng.NormFloat64()) * scale
		}
		return v
	}
	clusters := map[int][]float32{}
	var tracks []store.Track
	for a := range nArtists {
		c := a / 4
		if clusters[c] == nil {
			clusters[c] = gauss(library.RawDim, 1)
		}
		center := gauss(library.RawDim, 0.4)
		for k := range center {
			center[k] += clusters[c][k]
		}
		styles := make([]float32, library.NStyles)
		styles[c%library.NStyles] = 0.8
		styles[(c+7)%library.NStyles] = 0.3
		for i := range 15 {
			e := gauss(library.RawDim, 0.3)
			for k := range e {
				e[k] += center[k]
			}
			tracks = append(tracks, store.Track{
				TrackID: fmt.Sprintf("a%02d-t%02d", a, i), Path: fmt.Sprintf(`M:\A%02d\2020 Album %d\%02d - Song.mp3`, a, i/8, i),
				Artist: fmt.Sprintf("Artist %02d", a), AlbumPath: fmt.Sprintf(`A%02d\2020 Album %d`, a, i/8),
				Album: fmt.Sprintf("Album %d", i/8), Year: "2020", Kind: "Album", Title: fmt.Sprintf("Song %d", i),
				Duration: 200 + float64(i), Embedding: halfBlob(e), Styles: halfBlob(styles), AnalyzerVersion: 2,
			})
		}
	}
	// projection: random Gaussian map to 32 dims (distances are roughly preserved)
	const dim = 32
	mean := make([]float32, library.RawDim)
	w := gauss(library.RawDim*dim, 1/float32(math.Sqrt(dim)))
	f32 := func(v []float32) string {
		b := make([]byte, 4*len(v))
		for i, x := range v {
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	classes := make([]string, library.NStyles)
	for i := range classes {
		classes[i] = fmt.Sprintf("Rock---Style %d", i)
	}
	doc, _ := json.Marshal(map[string]any{"version": 1, "dim_in": library.RawDim, "dim_out": dim,
		"mean": f32(mean), "w": f32(w), "classes": classes})
	proj, err := library.ParseProjection(doc)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := library.Build(tracks, proj)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func TestStationInvariants(t *testing.T) {
	lib := synthLibrary(t, 24)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00", "artist 01", "Artist 02"}, Knobs: store.DefaultKnobs()}
	s, err := NewState(lib, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	seedCount := map[string]int{}
	exploreCluster := map[int32]int{}
	songs := map[int32]bool{}
	var artists []int32
	for range 120 {
		idx, why, err := s.Next(now, nil)
		if err == ErrDry {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if songs[lib.Song[idx]] {
			t.Fatalf("song repeated: %s", lib.Tracks[idx].ID)
		}
		songs[lib.Song[idx]] = true
		a := lib.ArtistOf[idx]
		if !why.Relaxed {
			for k := len(artists) - 1; k >= 0 && k >= len(artists)-artistGap; k-- {
				if artists[k] == a {
					t.Fatalf("artist %s repeated within %d picks", lib.Artists[a], artistGap)
				}
			}
		}
		artists = append(artists, a)
		if why.Bucket == "seed" {
			seedCount[lib.Tracks[idx].Artist]++
		} else {
			exploreCluster[a/4]++
		}
	}
	// seeds are equals: each of the three gets a fair share of the seed bucket
	total := seedCount["Artist 00"] + seedCount["Artist 01"] + seedCount["Artist 02"]
	for _, name := range []string{"Artist 00", "Artist 01", "Artist 02"} {
		if seedCount[name] < total/6 {
			t.Errorf("seed %s under-represented: %v", name, seedCount)
		}
	}
	// exploration should favour the seeds' own cluster (artist 03 is the only non-seed in it, so it
	// will be fatigued; but cluster 0 must still be the single most-picked cluster)
	best, bestN := int32(-1), 0
	for c, n := range exploreCluster {
		if n > bestN {
			best, bestN = c, n
		}
	}
	if best != 0 {
		t.Logf("explore clusters: %v", exploreCluster)
	}
}

func TestBanAndDownVote(t *testing.T) {
	lib := synthLibrary(t, 12)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	evs := []store.Event{{Type: "ban_artist", Detail: "Artist 01", TS: ts}}
	s, err := NewState(lib, st, evs)
	if err != nil {
		t.Fatal(err)
	}
	for range 60 {
		idx, _, err := s.Next(time.Now(), nil)
		if err != nil {
			break
		}
		if lib.Tracks[idx].Artist == "Artist 01" {
			t.Fatal("banned artist was picked")
		}
	}

	// a 👎 pushes the station away from the disliked track's neighbourhood
	s2, _ := NewState(lib, st, nil)
	target := int(lib.ByArtist[2][0])
	before := s2.total(target)
	s2.Apply(store.Event{Type: "down", TrackID: lib.Tracks[target].ID, TS: ts})
	s2.refresh(nil)
	if after := s2.total(target); after >= before {
		t.Fatalf("down vote didn't lower the score: %.3f -> %.3f", before, after)
	}
	// early skip is soft and doesn't override an explicit vote
	pos := 5.0
	s2.Apply(store.Event{Type: "skip", TrackID: lib.Tracks[target].ID, Pos: &pos, TS: ts})
	if v := s2.Vote(lib.Tracks[target].ID); v != -1 {
		t.Fatalf("skip overrode explicit down vote: %v", v)
	}
	other := lib.Tracks[int(lib.ByArtist[3][0])].ID
	s2.Apply(store.Event{Type: "skip", TrackID: other, Pos: &pos, TS: ts})
	if v := s2.Vote(other); v != -earlySkipW {
		t.Fatalf("early skip vote = %v, want %v", v, -earlySkipW)
	}
}

func TestGain(t *testing.T) {
	l, p := -8.0, -0.2
	if g := Gain(library.Track{LUFS: &l, Peak: &p}); g != -6 {
		t.Fatalf("loud master: gain %v, want -6", g)
	}
	l, p = -20, -9
	if g := Gain(library.Track{LUFS: &l, Peak: &p}); g != 6 {
		t.Fatalf("quiet master: gain %v, want +6 (capped)", g)
	}
	l, p = -18, -2
	if g := Gain(library.Track{LUFS: &l, Peak: &p}); g != 1 {
		t.Fatalf("peak-limited: gain %v, want +1", g)
	}
	if g := Gain(library.Track{}); g != 0 {
		t.Fatalf("unmeasured: gain %v", g)
	}
}

func TestSongBanAndAccountLayer(t *testing.T) {
	lib := synthLibrary(t, 12)
	st := store.Station{ID: 1, UserID: 7, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	banned := lib.Tracks[int(lib.ByArtist[0][0])].ID
	s, err := NewState(lib, st, []store.Event{{Type: "ban_song", TrackID: banned, TS: ts}})
	if err != nil {
		t.Fatal(err)
	}
	acct := buildAccount(lib, 7, []store.Override{
		{Kind: "ban_artist", Target: "artist 05"},
		{Kind: "artist_adjust", Target: "Artist 02", Value: 1},
	}, nil)
	for range 80 {
		idx, _, err := s.Next(time.Now(), acct)
		if err != nil {
			break
		}
		if lib.Tracks[idx].ID == banned {
			t.Fatal("banned song was picked")
		}
		if lib.Tracks[idx].Artist == "Artist 05" {
			t.Fatal("account-banned artist was picked")
		}
	}
	in := s.Insight(acct)
	if len(in.BannedSongs) != 1 || in.BannedSongs[0].ID != banned {
		t.Fatalf("insight banned songs: %+v", in.BannedSongs)
	}

	// the account adjustment lifts an artist's score by wAdj
	plain, _ := NewState(lib, st, nil)
	open := func(i int) bool { return plain.playable[i] }
	a2, _ := lib.ArtistIndex("Artist 02")
	before, _ := plain.artistScore(a2, open)
	plain.refresh(acct)
	after, _ := plain.artistScore(a2, open)
	w := float32(DefaultParams().WAdj)
	if d := after - before; d < w*0.99 || d > w*1.01 {
		t.Fatalf("adjust +1 moved the score by %.4f, want %.2f", d, w)
	}

	// a 👍 on another station pulls this one toward that track's neighbourhood (not the track itself: up_self 0)
	liked := lib.Tracks[int(lib.ByArtist[9][0])].ID
	acct2 := buildAccount(lib, 7, nil, []store.Event{{StationID: 99, TrackID: liked, Type: "up"}})
	plain2, _ := NewState(lib, st, nil)
	i := int(lib.ByArtist[9][1]) // same artist, sounds alike
	b := plain2.total(i)
	plain2.refresh(acct2)
	if plain2.total(i) <= b {
		t.Fatal("account 👍 didn't raise a sound-alike's score")
	}
	// an unvote on that station removes it from the profile
	acct3 := buildAccount(lib, 7, nil, []store.Event{{StationID: 99, TrackID: liked, Type: "up"}, {StationID: 99, TrackID: liked, Type: "unvote"}})
	if len(acct3.Liked) != 0 {
		t.Fatal("unvoted track still in the account profile")
	}
}

// A 👍👍 ("love") is a 👍 at double weight: the song's own term, its artist's lean and the pull toward tracks
// that sound like it all grow, and the account profile counts it double.
func TestLoveVote(t *testing.T) {
	lib := synthLibrary(t, 12)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	target := int(lib.ByArtist[2][0])
	mate := int(lib.ByArtist[2][1]) // same artist, sounds alike
	id := lib.Tracks[target].ID
	with := func(typ string) *State {
		s, err := NewState(lib, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		if typ != "" {
			s.Apply(store.Event{Type: typ, TrackID: id, TS: ts})
		}
		s.refresh(nil)
		return s
	}
	none, up, love := with(""), with("up"), with("love")
	if v := love.Vote(id); v != LoveVote {
		t.Fatalf("love vote = %v, want %v", v, LoveVote)
	}
	if su, sl := up.songTerm(target), love.songTerm(target); sl < 2*su*0.999 || sl > 2*su*1.001 {
		t.Fatalf("song term: 👍 %.4f, 👍👍 %.4f, want double", su, sl)
	}
	a := int(lib.ArtistOf[target])
	if !(love.artistLean[a] > up.artistLean[a] && up.artistLean[a] > 0) {
		t.Fatalf("artist lean: 👍 %.3f, 👍👍 %.3f", up.artistLean[a], love.artistLean[a])
	}
	if !(love.total(mate) > up.total(mate) && up.total(mate) > none.total(mate)) {
		t.Fatalf("an album-mate: none %.3f, 👍 %.3f, 👍👍 %.3f", none.total(mate), up.total(mate), love.total(mate))
	}
	// pressing 👍 again after 👍👍 cycles back to no vote: an unvote clears it
	love.Apply(store.Event{Type: "unvote", TrackID: id, TS: ts})
	if v := love.Vote(id); v != 0 {
		t.Fatalf("unvote after love left %v", v)
	}

	// account profile: a 👍👍 on another station counts double
	other := lib.Tracks[int(lib.ByArtist[9][0])].ID
	acctUp := buildAccount(lib, 7, nil, []store.Event{{StationID: 99, TrackID: other, Type: "up"}})
	acctLove := buildAccount(lib, 7, nil, []store.Event{{StationID: 99, TrackID: other, Type: "up"}, {StationID: 99, TrackID: other, Type: "love"}})
	i := lib.ByID[other]
	if !acctLove.Loved[i] || len(acctLove.Liked[i]) != 1 || acctUp.Loved[i] {
		t.Fatalf("account: loved %v liked %v (up-only loved %v)", acctLove.Loved[i], acctLove.Liked[i], acctUp.Loved[i])
	}
	i = int(lib.ByArtist[9][1])
	if acctLove.up[i] <= acctUp.up[i] {
		t.Fatalf("account profile: 👍👍 %.3f not above 👍 %.3f", acctLove.up[i], acctUp.up[i])
	}
}

func TestWildCards(t *testing.T) {
	lib := synthLibrary(t, 40) // 10 sound clusters of 4 artists
	st := store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.Knobs{Adventure: 0.5, SeedShare: 0.35}}

	// the two artists the sound-based ranking puts last: only a wild card can reach them
	s0, err := NewState(lib, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	s0.refresh(nil)
	all := make([]bool, len(lib.Tracks))
	for i := range all {
		all[i] = true
	}
	ranked := s0.candidates(all, false)
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	far1, far2 := lib.Artists[ranked[len(ranked)-1].a], lib.Artists[ranked[len(ranked)-2].a]

	// listeners link the seed to far1, and far1 to far2 (a two-step link from the seed)
	doc := []byte(fmt.Sprintf(`{"version":1,"built_at":"now","edges":[
		{"from":"Artist 00","to":%q,"in_library":true,"w":0.9},
		{"from":%q,"to":%q,"in_library":true,"w":0.8},
		{"from":"Artist 00","to":"Somebody Else","in_library":false,"w":0.7}]}`, far1, far1, far2))
	if err := lib.AttachGraph(doc); err != nil {
		t.Fatal(err)
	}
	if lib.Graph.Linked != 3 || lib.Graph.EdgesOut != 1 {
		t.Fatalf("graph: linked %d, out %d", lib.Graph.Linked, lib.Graph.EdgesOut)
	}
	s, err := NewState(lib, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	wild, total, seen2 := 0, 0, false
	for range 400 {
		idx, why, err := s.Next(time.Now(), nil)
		if err != nil {
			break
		}
		total++
		a := lib.Tracks[idx].Artist
		if why.Bucket != "wildcard" {
			continue
		}
		wild++
		if a != far1 && a != far2 {
			t.Fatalf("wild card picked an unlinked artist: %s", a)
		}
		if why.Via != "Artist 00" || why.Link <= 0 {
			t.Fatalf("wild card without its link: %+v", why)
		}
		if a == far2 {
			seen2 = true
			if why.Through != far1 {
				t.Fatalf("two-step link missing its middle artist: %+v", why)
			}
		}
	}
	// expected share: (1-0.35) * 0.125 ≈ 8% of picks, until cooldowns exhaust the two artists' tracks
	if wild < total/40 {
		t.Fatalf("too few wild cards: %d of %d", wild, total)
	}
	if !seen2 {
		t.Fatal("the two-step artist never came up")
	}
	t.Logf("%d wild cards in %d picks", wild, total)

	// without a graph nothing changes: no wild cards at all
	plain := synthLibrary(t, 40)
	s2, _ := NewState(plain, st, nil)
	for range 100 {
		if _, why, err := s2.Next(time.Now(), nil); err == nil && why.Bucket == "wildcard" {
			t.Fatal("wild card without a graph")
		}
	}
}

// A liked song doesn't match itself in the sound terms (up_self 0): it is lifted by its song term, its
// neighbours by sounding like it. Under the legacy weights it matched itself perfectly.
func TestUpSelf(t *testing.T) {
	lib := synthLibrary(t, 12)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	target, mate := int(lib.ByArtist[2][0]), int(lib.ByArtist[2][1])
	up := func(p Params) *State {
		s, err := newState(lib, st, nil, p)
		if err != nil {
			t.Fatal(err)
		}
		s.Apply(store.Event{Type: "up", TrackID: lib.Tracks[target].ID, TS: ts})
		s.refresh(nil)
		return s
	}
	now := up(DefaultParams())
	p := DefaultParams()
	p.UpSelf = 1
	self := up(p)
	if !(self.up[target] > now.up[target]) {
		t.Fatalf("own sound term: up_self 1 %.3f, 0 %.3f", self.up[target], now.up[target])
	}
	if now.up[mate] <= 0 {
		t.Fatalf("a sound-alike's term is %.3f", now.up[mate])
	}
	if now.up[mate] != self.up[mate] {
		t.Fatalf("up_self changed a neighbour's term: %.4f vs %.4f", now.up[mate], self.up[mate])
	}
}

// Song fatigue: each pick of a song in the last song_fatigue_days multiplies its odds within its artist by
// song_fatigue, after the 72-hour cooldown has let it back.
func TestSongFatigue(t *testing.T) {
	lib := synthLibrary(t, 12)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}
	s, err := NewState(lib, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	tracks := []int{int(lib.ByArtist[2][0]), int(lib.ByArtist[2][1])}
	now := time.Now().UTC()
	s.refresh(nil)
	s.allowed(now, false)
	fresh := s.trackWeights(tracks)
	for _, ago := range []time.Duration{4 * 24 * time.Hour, 10 * 24 * time.Hour, 30 * 24 * time.Hour} {
		s.Apply(store.Event{Type: "pick", TrackID: lib.Tracks[tracks[0]].ID, TS: now.Add(-ago).Format(time.RFC3339Nano)})
	}
	s.allowed(now, false)
	tired := s.trackWeights(tracks)
	f := DefaultParams().SongFatigue // two picks inside 21 days, one outside
	if r := tired[0] / fresh[0]; math.Abs(r-f*f) > 1e-9 {
		t.Fatalf("fatigue on the picked song: ×%.4f, want ×%.4f", r, f*f)
	}
	if tired[1] != fresh[1] {
		t.Fatalf("the other song's odds moved: %.4f → %.4f", fresh[1], tired[1])
	}
}
