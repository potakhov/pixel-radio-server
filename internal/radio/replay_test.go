package radio

import (
	"context"
	"math"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/store"
)

// PickProbs must be the lottery Next draws from: it sums to 1, never gives a drawn track zero, and matches
// the frequencies of many first picks.
func TestPickProbsMatchNext(t *testing.T) {
	lib := synthLibrary(t, 24)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00", "Artist 01"}, Knobs: store.DefaultKnobs()}
	s, err := NewState(lib, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for k := range 60 {
		now = now.Add(4 * time.Minute)
		probs := s.PickProbs(now, nil)
		var sum float64
		for _, p := range probs {
			sum += p
		}
		if math.Abs(sum-1) > 1e-9 {
			t.Fatalf("pick %d: probabilities sum to %v", k, sum)
		}
		idx, _, err := s.Next(now, nil)
		if err != nil {
			t.Fatal(err)
		}
		if probs[idx] == 0 {
			t.Fatalf("pick %d drew a track PickProbs gives no chance", k)
		}
		if k == 30 { // a 👍 midway, so the vote terms are in play
			s.Apply(store.Event{Type: "up", TrackID: lib.Tracks[idx].ID, TS: now.UTC().Format(time.RFC3339Nano)})
		}
	}

	// frequencies of the first pick from a fresh state
	s0, _ := NewState(lib, st, nil)
	want := s0.PickProbs(now, nil)
	const n = 6000
	got := make([]float64, len(want))
	for k := range n {
		c := s0.withParams(s0.p)
		c.rng = rand.New(rand.NewPCG(uint64(k), 7))
		idx, _, err := c.Next(now, nil)
		if err != nil {
			t.Fatal(err)
		}
		got[idx] += 1.0 / n
	}
	var tv float64
	for i := range want {
		tv += math.Abs(want[i]-got[i]) / 2
	}
	if tv > 0.06 {
		t.Fatalf("first-pick frequencies are %.3f (total variation) away from PickProbs", tv)
	}
}

func TestJudge(t *testing.T) {
	pos := func(v float64) *float64 { return &v }
	evs := []store.Event{
		{Type: "pick", TrackID: "a"}, {Type: "pick", TrackID: "b"}, {Type: "pick", TrackID: "c"}, {Type: "pick", TrackID: "d"},
		{Type: "play_start", TrackID: "a"}, {Type: "play_end", TrackID: "a"}, {Type: "up", TrackID: "a"}, // 0: 👍 beats played
		{Type: "skip", TrackID: "b", Pos: pos(12)},                   // 1: early skip
		{Type: "skip", TrackID: "c", Pos: pos(95)},                   // 2: late skip, none
		{Type: "down", TrackID: "d"}, {Type: "unvote", TrackID: "d"}, // 3: withdrawn, never played
		{Type: "pick", TrackID: "a"}, {Type: "play_end", TrackID: "a"}, // 11: played
	}
	got := judge(evs)
	want := map[int]string{0: VerdictUp, 1: VerdictEarlySkip, 11: VerdictPlayed}
	if len(got) != len(want) {
		t.Fatalf("verdicts %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("verdicts %v, want %v", got, want)
		}
	}
}

// The replay sees each pick as it was: the baseline reproduces every logged pick, a variant equal to the
// baseline changes nothing, and a 👍 cast after a pick (here on another station) can't lift that pick.
func TestReplay(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	uid, _ := st.CreateUser(ctx, "alex", "x", true)
	station, _ := st.CreateStation(ctx, store.Station{UserID: uid, Name: "Doom", Seeds: []string{"Artist 00", "Artist 01"}, Knobs: store.DefaultKnobs()})
	other, _ := st.CreateStation(ctx, store.Station{UserID: uid, Name: "Other", Seeds: []string{"Artist 05"}, Knobs: store.DefaultKnobs()})
	e := NewEngine(st, nil)
	e.SetLibrary(synthLibrary(t, 24))

	// 30 real picks, each with a verdict before the next, as a listener would
	pos := func(v float64) *float64 { return &v }
	var picks []Pick
	for k := range 30 {
		ps, err := e.Next(ctx, station, 1)
		if err != nil {
			t.Fatal(err)
		}
		picks = append(picks, ps[0])
		ev := store.Event{StationID: station.ID, UserID: uid, TrackID: ps[0].TrackID, TS: time.Now().UTC().Format(time.RFC3339Nano)}
		switch k % 3 {
		case 0:
			ev.Type = "up"
		case 1:
			ev.Type, ev.Pos = "skip", pos(10)
		default:
			ev.Type = "play_end"
		}
		if err := e.Record(ctx, []store.Event{ev}); err != nil {
			t.Fatal(err)
		}
	}
	variants := []ReplayVariant{{"default", DefaultParams()}, {"same", DefaultParams()}, {"no up", mustWith(t, DefaultParams(), "w_up=0")}}
	since := time.Now().Add(-time.Hour)
	rep, err := e.Replay(ctx, station, variants, since)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Logged != 30 || rep.Judged != 30 || rep.Missed != 0 {
		t.Fatalf("logged %d judged %d missed %d", rep.Logged, rep.Judged, rep.Missed)
	}
	if math.Abs(rep.Net[1]-1) > 1e-9 || math.Abs(rep.Net[0]-1) > 1e-9 {
		t.Fatalf("an identical variant moved: net %v", rep.Net)
	}
	changed := false
	for _, p := range rep.Picks {
		changed = changed || p.Prob[2] != p.Prob[0]
	}
	if !changed {
		t.Fatal("w_up=0 changed no pick")
	}

	// a later 👍 elsewhere on the first pick's track must not reach back
	later := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	if err := e.Record(ctx, []store.Event{{StationID: other.ID, UserID: uid, TrackID: picks[0].TrackID, Type: "up", TS: later}}); err != nil {
		t.Fatal(err)
	}
	rep2, err := e.Replay(ctx, station, variants, since)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Picks[0].Prob[0] != rep.Picks[0].Prob[0] {
		t.Fatalf("a later vote changed an earlier pick's odds: %v -> %v", rep.Picks[0].Prob[0], rep2.Picks[0].Prob[0])
	}
}

// Votes act at three ranges: the song itself heavily, its artist lightly, near neighbours by sound.
func TestVoteRanges(t *testing.T) {
	lib := synthLibrary(t, 12)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}
	s, _ := NewState(lib, st, nil)
	a := 3
	tracks := lib.ByArtist[a]
	voted, sibling := int(tracks[0]), int(tracks[1])
	before := map[int]float32{voted: s.total(voted), sibling: s.total(sibling)}
	s.Apply(store.Event{Type: "down", TrackID: lib.Tracks[voted].ID, TS: time.Now().UTC().Format(time.RFC3339Nano)})
	s.refresh(nil)
	p := DefaultParams()
	dropSong := before[voted] - s.total(voted)
	dropSibling := before[sibling] - s.total(sibling)
	if dropSong < float32(p.WSongDown) {
		t.Fatalf("👎 lowered its own song by %.3f, want at least w_song_down %.2f", dropSong, p.WSongDown)
	}
	if lean := s.artistLean[a]; lean > -0.15 || lean < -0.2 {
		t.Fatalf("one 👎 leans the artist by %.3f, want about -0.46·artist_lean", lean)
	}
	// another track by the artist pays the lean, plus the sound term only as far as it is a near neighbour
	lean := float32(p.WAdj) * float32(-s.artistLean[a])
	sound := float32(p.WDown) * kernel(lib.Cos(voted, sibling), p.DownFloor)
	if d := dropSibling - lean - sound; d > 1e-4 || d < -1e-4 {
		t.Fatalf("👎 moved another track by the artist by %.4f, want lean %.4f + sound %.4f", dropSibling, lean, sound)
	}
	if dropSibling >= dropSong/2 {
		t.Fatalf("👎 hit another track by the artist (%.3f) about as hard as the song (%.3f)", dropSibling, dropSong)
	}
	if w := s.why(voted, false, 1, 1); w.Song >= 0 || w.Lean >= 0 || w.Adjust != 0 {
		t.Fatalf("why: %+v", w)
	}
}

func mustWith(t *testing.T, p Params, spec string) Params {
	t.Helper()
	q, err := p.With(spec)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestParamsWith(t *testing.T) {
	p, err := DefaultParams().With("w_up=0.7, down_floor=0.8,adventure=0.3")
	if err != nil || p.WUp != 0.7 || p.DownFloor != 0.8 || p.Adventure == nil || *p.Adventure != 0.3 || p.WSeed != 0.55 {
		t.Fatalf("%+v %v", p, err)
	}
	for _, bad := range []string{"w_upp=1", "track_tau=0", "down_floor=1", "w_up", "adventure=2"} {
		if _, err := DefaultParams().With(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A pick the player dropped unplayed holds nothing against its track: no cooldown, no gap, no fatigue.
func TestDiscardForgetsAPick(t *testing.T) {
	lib := synthLibrary(t, 12)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}
	s, _ := NewState(lib, st, nil)
	now := time.Now()
	idx, _, err := s.Next(now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok := s.allowed(now, false); ok[idx] || s.recentPlays(int(lib.ArtistOf[idx])) != 1 {
		t.Fatal("a fresh pick should be on cooldown and count as recent")
	}
	s.Apply(store.Event{Type: "discard", TrackID: lib.Tracks[idx].ID, TS: now.UTC().Format(time.RFC3339Nano)})
	if ok := s.allowed(now, false); !ok[idx] || s.recentPlays(int(lib.ArtistOf[idx])) != 0 || len(s.picks) != 0 {
		t.Fatalf("discarded pick still held: allowed %v, recent %d, picks %d", ok[idx], s.recentPlays(int(lib.ArtistOf[idx])), len(s.picks))
	}
}

// A full play is a weak 👍 by sound only; a vote fades with plays on the station, down to the floor, and the
// song's own term never fades.
func TestFullPlayAndFading(t *testing.T) {
	lib := synthLibrary(t, 12)
	st := store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	tracks := lib.ByArtist[3]
	played, sibling := int(tracks[0]), int(tracks[1])
	id := lib.Tracks[played].ID

	p := mustWith(t, DefaultParams(), "w_played=0.25")
	s, _ := newState(lib, st, nil, p)
	s.refresh(nil)
	before := s.total(sibling)
	s.Apply(store.Event{Type: "play_start", TrackID: id, TS: ts})
	s.Apply(store.Event{Type: "play_end", TrackID: id, TS: ts})
	s.refresh(nil)
	gain := s.total(sibling) - before
	if gain <= 0 || s.songTerm(played) != 0 || s.artistLean[3] != 0 || s.likedArtist[3] {
		t.Fatalf("full play: sibling gain %.4f, song %.3f, lean %.3f, liked %v", gain, s.songTerm(played), s.artistLean[3], s.likedArtist[3])
	}
	// an explicit vote replaces the full play
	s.Apply(store.Event{Type: "up", TrackID: id, TS: ts})
	s.refresh(nil)
	if up := s.total(sibling) - before; up <= gain*2 {
		t.Fatalf("a 👍 should outweigh a full play: %.4f vs %.4f", up, gain)
	}

	// fading: after one half-life of plays the sound and lean halve; the song term holds
	p = mustWith(t, DefaultParams(), "vote_half_life=20,vote_floor=0.25")
	s, _ = newState(lib, st, nil, p)
	s.Apply(store.Event{Type: "up", TrackID: id, TS: ts})
	s.refresh(nil)
	up0, lean0, song0 := s.up[sibling], s.artistLean[3], s.songTerm(played)
	other := lib.Tracks[lib.ByArtist[7][0]].ID
	for range 20 {
		s.Apply(store.Event{Type: "play_start", TrackID: other, TS: ts})
	}
	s.refresh(nil)
	if r := s.up[sibling] / up0; r < 0.49 || r > 0.51 {
		t.Fatalf("after one half-life the 👍 sound term is ×%.3f, want ×0.5", r)
	}
	if s.artistLean[3] >= lean0 || s.songTerm(played) != song0 {
		t.Fatalf("lean %.3f (was %.3f), song %.3f (was %.3f)", s.artistLean[3], lean0, s.songTerm(played), song0)
	}
	for range 200 {
		s.Apply(store.Event{Type: "play_start", TrackID: other, TS: ts})
	}
	s.refresh(nil)
	if r := s.up[sibling] / up0; r < 0.249 || r > 0.251 {
		t.Fatalf("a long-faded 👍 is ×%.3f, want the floor 0.25", r)
	}
}

// The third 👎 on one artist's tracks in a station suggests a ban, until the artist is banned.
func TestBanSuggestion(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	uid, _ := st.CreateUser(ctx, "alex", "x", true)
	station, _ := st.CreateStation(ctx, store.Station{UserID: uid, Name: "Doom", Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()})
	e := NewEngine(st, nil)
	lib := synthLibrary(t, 12)
	e.SetLibrary(lib)
	down := func(i int32, typ string) (string, int) {
		t.Helper()
		ev := store.Event{StationID: station.ID, UserID: uid, TrackID: lib.Tracks[i].ID, Type: typ, Detail: "Artist 05",
			TS: time.Now().UTC().Format(time.RFC3339Nano)}
		if err := e.Record(ctx, []store.Event{ev}); err != nil {
			t.Fatal(err)
		}
		a, n, err := e.BanSuggestion(ctx, station, ev.TrackID)
		if err != nil {
			t.Fatal(err)
		}
		return a, n
	}
	for _, i := range lib.ByArtist[0][:3] {
		if a, _ := down(i, "down"); a != "" {
			t.Fatalf("suggested banning a seed artist: %q", a)
		}
	}
	tracks := lib.ByArtist[5]
	for k, want := range []string{"", "", "Artist 05"} {
		if a, n := down(tracks[k], "down"); a != want || n != k+1 {
			t.Fatalf("👎 %d: suggestion %q after %d", k+1, a, n)
		}
	}
	down(tracks[3], "ban_artist")
	if a, _ := down(tracks[4], "down"); a != "" {
		t.Fatalf("suggested a ban on a banned artist: %q", a)
	}
}

// Votes, bans and adjustments outlive the 90-day history a state is built from; picks and plays don't.
func TestStandingEventsNeverExpire(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	uid, _ := st.CreateUser(ctx, "alex", "x", true)
	station, _ := st.CreateStation(ctx, store.Station{UserID: uid, Name: "Doom", Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()})
	e := NewEngine(st, nil)
	lib := synthLibrary(t, 12)
	e.SetLibrary(lib)
	old := time.Now().Add(-100 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	liked, played := lib.Tracks[lib.ByArtist[2][0]].ID, lib.Tracks[lib.ByArtist[3][0]].ID
	err = st.AddEvents(ctx, []store.Event{
		{StationID: station.ID, UserID: uid, Type: "ban_artist", Detail: "Artist 05", TS: old},
		{StationID: station.ID, UserID: uid, Type: "up", TrackID: liked, TS: old},
		{StationID: station.ID, UserID: uid, Type: "pick", TrackID: played, TS: old},
		{StationID: station.ID, UserID: uid, Type: "play_start", TrackID: played, TS: old},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	s, _, err := e.state(ctx, station)
	e.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !s.banned[5] || s.Vote(liked) != 1 {
		t.Fatalf("a 100-day-old ban or 👍 was dropped: banned %v, vote %v", s.banned[5], s.Vote(liked))
	}
	if len(s.picks) != 0 || s.plays != 0 {
		t.Fatalf("old picks and plays should stay outside the history: %d picks, %d plays", len(s.picks), s.plays)
	}
}

// A phone's offline play (local_pick) holds a cooldown like a pick, but its outcome never judges the
// recommender's earlier pick of the same track.
func TestLocalPick(t *testing.T) {
	evs := []store.Event{
		{Type: "pick", TrackID: "a"}, {Type: "play_end", TrackID: "a"}, // 0: played
		{Type: "local_pick", TrackID: "a"}, {Type: "play_start", TrackID: "a"}, {Type: "down", TrackID: "a"},
	}
	got := judge(evs)
	if len(got) != 1 || got[0] != VerdictPlayed {
		t.Fatalf("judge = %v, want only the server pick, played", got)
	}

	lib := synthLibrary(t, 8)
	s, err := NewState(lib, store.Station{ID: 1, Seeds: []string{"Artist 00"}, Knobs: store.DefaultKnobs()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Apply(store.Event{Type: "local_pick", TrackID: lib.Tracks[0].ID, TS: time.Now().UTC().Format(time.RFC3339Nano)})
	if len(s.picks) != 1 || s.picks[0].idx != 0 {
		t.Fatalf("picks after a local_pick = %v, want the track on cooldown", s.picks)
	}
}
