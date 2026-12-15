package radio

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// Pick is what a client gets for one queued track.
type Pick struct {
	TrackID  string   `json:"track_id"`
	Artist   string   `json:"artist"`
	Title    string   `json:"title"`
	Album    string   `json:"album"`
	Year     string   `json:"year"`
	Duration float64  `json:"duration"`
	GainDB   float64  `json:"gain_db"` // R128 normalization to TargetLUFS, peak-limited
	Vote     float32  `json:"vote"`
	Styles   []string `json:"styles"`
	Why      Why      `json:"why"`
}

// TargetLUFS is the playback loudness target (the common streaming reference).
const TargetLUFS = -14.0

// Gain computes the normalization gain for a track: to TargetLUFS, never pushing the sample
// peak above -1 dBFS, and never boosting more than 6 dB.
func Gain(t library.Track) float64 {
	if t.LUFS == nil {
		return 0
	}
	g := TargetLUFS - *t.LUFS
	if t.Peak != nil {
		g = math.Min(g, -1-*t.Peak)
	}
	return math.Round(math.Min(g, 6)*100) / 100
}

// Account is the layer shared by all of a user's stations: account-wide overrides, and the
// 👍 profile (every track the user currently likes on any station). Immutable once built.
type Account struct {
	UserID        int64
	BannedArtists map[int]bool
	BannedSongs   map[int32]bool
	Adjust        map[int]float64
	Overrides     []store.Override
	Liked         map[int][]int64 // track index -> stations where it is 👍 or 👍👍 (empty: liked in playlists only)
	InPlaylists   map[int][]int64 // track index -> playlists where it is 👍 or 👍👍
	Kept          map[int]bool    // track index -> liked on a station or playlist since deleted (store.kept_likes)
	Loved         map[int]bool    // track index -> 👍👍 on at least one station or playlist (counts double in the profile)
	up            []float32
}

func buildAccount(lib *library.Library, userID int64, ovs []store.Override, votes []store.Event) *Account {
	return buildAccountCols(lib, userID, ovs, votes, nil, DefaultParams().UpSelf)
}

// buildAccountCols is buildAccount with the replay's cosine cache and a variant's UpSelf.
func buildAccountCols(lib *library.Library, userID int64, ovs []store.Override, votes []store.Event, cols *simCols, upSelf float64) *Account {
	a := &Account{UserID: userID, BannedArtists: map[int]bool{}, BannedSongs: map[int32]bool{},
		Adjust: map[int]float64{}, Overrides: ovs, Liked: map[int][]int64{}, InPlaylists: map[int][]int64{}, Kept: map[int]bool{}, Loved: map[int]bool{}}
	for _, o := range ovs {
		switch o.Kind {
		case "ban_artist":
			if i, ok := lib.ArtistIndex(o.Target); ok {
				a.BannedArtists[i] = true
			}
		case "ban_song":
			if i, ok := lib.ByID[o.Target]; ok {
				a.BannedSongs[lib.Song[i]] = true
			}
		case "artist_adjust":
			if i, ok := lib.ArtistIndex(o.Target); ok && o.Value != 0 {
				a.Adjust[i] = clampAdj(o.Value)
			}
		}
	}
	type key struct {
		station, playlist int64
		track             string
	}
	latest := map[key]string{}
	for _, e := range votes {
		latest[key{e.StationID, e.PlaylistID, e.TrackID}] = e.Type
	}
	for k, typ := range latest {
		if i, ok := lib.ByID[k.track]; ok && (typ == "up" || typ == "love") {
			if k.playlist != 0 || k.station == 0 { // a playlist's, or a kept like of a deleted station or playlist
				if k.playlist != 0 {
					a.InPlaylists[i] = append(a.InPlaylists[i], k.playlist)
				} else {
					a.Kept[i] = true
				}
				if _, ok := a.Liked[i]; !ok {
					a.Liked[i] = []int64{} // in the set, with no station
				}
			} else {
				a.Liked[i] = append(a.Liked[i], k.station)
			}
			if typ == "love" {
				a.Loved[i] = true
			}
		}
	}
	ups := make([]int, 0, len(a.Liked))
	for i := range a.Liked {
		ups = append(ups, i)
	}
	sort.Ints(ups) // map order would make float sums differ run to run
	var w []float32
	if len(a.Loved) > 0 {
		w = make([]float32, len(ups))
		for k, i := range ups {
			w[k] = 1
			if a.Loved[i] {
				w[k] = LoveVote
			}
		}
	}
	a.up = topKMeanKernel(lib, ups, w, upTopK, 0, cols, float32(upSelf))
	return a
}

// Engine owns the current library, the per-user accounts and the per-station states.
type Engine struct {
	store *store.Store
	log   *slog.Logger

	mu       sync.Mutex
	lib      *library.Library
	states   map[int64]*State
	accounts map[int64]*Account
}

// NewEngine creates an engine; SetLibrary must be called before stations can play.
func NewEngine(st *store.Store, log *slog.Logger) *Engine {
	return &Engine{store: st, log: log, states: map[int64]*State{}, accounts: map[int64]*Account{}}
}

// ErrNoLibrary means nothing has been analyzed and imported yet.
var ErrNoLibrary = errors.New("the library hasn't been imported yet")

// Library returns the current library (nil before the first import).
func (e *Engine) Library() *library.Library {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lib
}

// SetLibrary swaps in a new library and drops every cached state (they rebuild lazily).
func (e *Engine) SetLibrary(lib *library.Library) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lib = lib
	e.states = map[int64]*State{}
	e.accounts = map[int64]*Account{}
}

// Reload rebuilds the library from the store.
func (e *Engine) Reload(ctx context.Context) error {
	pb, err := e.store.GetMeta(ctx, "projection")
	if errors.Is(err, store.ErrNotFound) {
		return ErrNoLibrary
	}
	if err != nil {
		return err
	}
	proj, err := library.ParseProjection(pb)
	if err != nil {
		return err
	}
	tracks, err := e.store.PresentTracks(ctx)
	if err != nil {
		return err
	}
	t0 := time.Now()
	lib, err := library.Build(tracks, proj)
	if err != nil {
		return err
	}
	if gb, err := e.store.GetMeta(ctx, "artist_graph"); err == nil {
		if err := lib.AttachGraph(gb); err != nil {
			e.log.Warn("artist graph unreadable; wild cards off", "err", err)
		}
	}
	linked := 0
	if lib.Graph != nil {
		linked = lib.Graph.Linked
	}
	e.log.Info("library loaded", "tracks", len(lib.Tracks), "artists", len(lib.Artists), "dim", lib.Dim,
		"graph_linked_artists", linked, "took", time.Since(t0).Round(time.Millisecond))
	e.SetLibrary(lib)
	return nil
}

// Invalidate drops a station's cached state (after its seeds or knobs change).
func (e *Engine) Invalidate(stationID int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.states, stationID)
}

// account returns the user's account layer, building it if needed. Call with e.mu held.
func (e *Engine) account(ctx context.Context, userID int64) (*Account, error) {
	if a, ok := e.accounts[userID]; ok {
		return a, nil
	}
	ovs, err := e.store.Overrides(ctx, userID)
	if err != nil {
		return nil, err
	}
	votes, err := e.store.UserVoteEvents(ctx, userID)
	if err != nil {
		return nil, err
	}
	a := buildAccount(e.lib, userID, ovs, votes)
	e.accounts[userID] = a
	return a, nil
}

// state returns the station's state, building it if needed. Call with e.mu held.
func (e *Engine) state(ctx context.Context, st store.Station) (*State, *Account, error) {
	if e.lib == nil {
		return nil, nil, ErrNoLibrary
	}
	acct, err := e.account(ctx, st.UserID)
	if err != nil {
		return nil, nil, err
	}
	if s, ok := e.states[st.ID]; ok {
		return s, acct, nil
	}
	since := time.Now().Add(-historyHorizon).UTC().Format(time.RFC3339Nano)
	evs, err := e.store.StationHistory(ctx, st.ID, since)
	if err != nil {
		return nil, nil, err
	}
	s, err := NewState(e.lib, st, evs)
	if err != nil {
		return nil, nil, err
	}
	e.states[st.ID] = s
	return s, acct, nil
}

// Next picks n tracks for a station and logs them as pick events.
func (e *Engine) Next(ctx context.Context, st store.Station, n int) ([]Pick, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, acct, err := e.state(ctx, st)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var out []Pick
	var evs []store.Event
	for range n {
		idx, why, err := s.Next(now, acct)
		if err != nil {
			if len(out) > 0 {
				break
			}
			return nil, err
		}
		t := e.lib.Tracks[idx]
		out = append(out, Pick{TrackID: t.ID, Artist: t.Artist, Title: t.Title, Album: t.Album, Year: t.Year,
			Duration: t.Duration, GainDB: Gain(t), Vote: s.Vote(t.ID), Styles: e.lib.TopStyles(idx, 3), Why: why})
		detail, _ := json.Marshal(why)
		evs = append(evs, store.Event{StationID: st.ID, UserID: st.UserID, TrackID: t.ID, Type: "pick",
			Detail: string(detail), TS: now.Format(time.RFC3339Nano)})
	}
	if err := e.store.AddEvents(ctx, evs); err != nil {
		return nil, err
	}
	_ = e.store.TouchStation(ctx, st.ID)
	return out, nil
}

// Record persists client events and folds them into the cached state, if any.
func (e *Engine) Record(ctx context.Context, evs []store.Event) error {
	if err := e.store.AddEvents(ctx, evs); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range evs {
		if s, ok := e.states[ev.StationID]; ok {
			s.Apply(ev)
		}
		if ev.Type == "up" || ev.Type == "love" || ev.Type == "down" || ev.Type == "unvote" {
			delete(e.accounts, ev.UserID) // the 👍 profile changed
		}
	}
	return nil
}

// RecordPlaylist logs a playlist's events. Stations never see them; a vote changes the account's 👍 profile.
func (e *Engine) RecordPlaylist(ctx context.Context, evs []store.Event) error {
	if err := e.store.AddPlaylistEvents(ctx, evs); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range evs {
		if ev.Type == "up" || ev.Type == "love" || ev.Type == "unvote" {
			delete(e.accounts, ev.UserID)
		}
	}
	return nil
}

// BanSuggestAt is the number of 👎 on one artist's tracks in a station after which the player offers a ban.
const BanSuggestAt = 3

// BanSuggestion names the artist of a just-👎 track when the station now holds BanSuggestAt or more 👎 on
// that artist's tracks and nothing bans it yet; "" otherwise. Seed artists are never suggested.
func (e *Engine) BanSuggestion(ctx context.Context, st store.Station, trackID string) (string, int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, acct, err := e.state(ctx, st)
	if err != nil {
		return "", 0, err
	}
	i, ok := s.lib.ByID[trackID]
	if !ok {
		return "", 0, nil
	}
	a := int(s.lib.ArtistOf[i])
	if s.banned[a] || acct != nil && acct.BannedArtists[a] || slices.Contains(s.seeds, a) {
		return "", 0, nil
	}
	n := 0
	for id, v := range s.votes {
		if v <= -1 && int(s.lib.ArtistOf[s.lib.ByID[id]]) == a {
			n++
		}
	}
	if n < BanSuggestAt {
		return "", n, nil
	}
	return s.lib.Artists[a], n, nil
}

// SetOverride saves an account-wide override (value 0 on artist_adjust removes it).
func (e *Engine) SetOverride(ctx context.Context, userID int64, o store.Override) error {
	var err error
	if o.Kind == "artist_adjust" && o.Value == 0 {
		err = e.store.DeleteOverride(ctx, userID, o.Kind, o.Target)
	} else {
		err = e.store.SetOverride(ctx, userID, o)
	}
	if err != nil {
		return err
	}
	e.mu.Lock()
	delete(e.accounts, userID)
	e.mu.Unlock()
	return nil
}

// DeleteOverride removes an account-wide override.
func (e *Engine) DeleteOverride(ctx context.Context, userID int64, kind, target string) error {
	if err := e.store.DeleteOverride(ctx, userID, kind, target); err != nil {
		return err
	}
	e.mu.Lock()
	delete(e.accounts, userID)
	e.mu.Unlock()
	return nil
}

// StationInfo is extra per-station state for the UI.
type StationInfo struct {
	Banned  []string `json:"banned"`
	Missing []string `json:"missing_seeds"` // seeds not found in the library
}

// Info reports a station's bans and unknown seeds.
func (e *Engine) Info(ctx context.Context, st store.Station) (StationInfo, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	info := StationInfo{Banned: []string{}, Missing: []string{}}
	if e.lib == nil {
		return info, nil
	}
	for _, name := range st.Seeds {
		if _, ok := e.lib.ArtistIndex(name); !ok {
			info.Missing = append(info.Missing, name)
		}
	}
	if s, _, err := e.state(ctx, st); err == nil {
		info.Banned = s.Banned()
	}
	return info, nil
}

// RecentPick is one entry of a station's recent-picks list.
type RecentPick struct {
	Track   TrackRef `json:"track"`
	At      string   `json:"at"`
	Why     Why      `json:"why"`
	Outcome string   `json:"outcome"` // playing | played | skipped | stopped | replaced (dropped unplayed) | queued (never started)
	Pos     float64  `json:"pos,omitempty"`
	Offline bool     `json:"offline,omitempty"` // a phone chose it from its cache while offline (no why)
}

// StationInsight is the tuning page's data for one station.
type StationInsight struct {
	Insight
	Recent []RecentPick `json:"recent"`
}

// StationInsight snapshots a station's scoring state and its last 50 picks.
func (e *Engine) StationInsight(ctx context.Context, st store.Station) (StationInsight, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, acct, err := e.state(ctx, st)
	if err != nil {
		return StationInsight{}, err
	}
	out := StationInsight{Insight: s.Insight(acct), Recent: []RecentPick{}}
	evs, err := e.store.Events(ctx, st.ID, time.Now().Add(-14*24*time.Hour).UTC().Format(time.RFC3339Nano))
	if err != nil {
		return out, err
	}
	// walk newest first; an outcome event belongs to the latest pick of the same track before it
	outcome := map[string]RecentPick{}
	sawPlaying := false
	for k := len(evs) - 1; k >= 0 && len(out.Recent) < 50; k-- {
		ev := evs[k]
		switch ev.Type {
		case "discard":
			if _, seen := outcome[ev.TrackID]; !seen {
				outcome[ev.TrackID] = RecentPick{Outcome: "replaced"}
			}
		case "skip", "play_end", "play_start":
			if _, seen := outcome[ev.TrackID]; !seen || ev.Type != "play_start" {
				o := RecentPick{Outcome: map[string]string{"skip": "skipped", "play_end": "played", "play_start": "playing"}[ev.Type]}
				if ev.Pos != nil {
					o.Pos = *ev.Pos
				}
				if prev, seen := outcome[ev.TrackID]; !seen || prev.Outcome == "playing" {
					outcome[ev.TrackID] = o
				}
			}
		case "pick", "local_pick":
			i, ok := e.lib.ByID[ev.TrackID]
			if !ok {
				continue
			}
			rp := RecentPick{Track: ref(e.lib, i), At: ev.TS, Outcome: "queued", Offline: ev.Type == "local_pick"}
			if !rp.Offline {
				_ = json.Unmarshal([]byte(ev.Detail), &rp.Why)
			}
			if o, ok := outcome[ev.TrackID]; ok {
				rp.Outcome, rp.Pos = o.Outcome, o.Pos
				delete(outcome, ev.TrackID)
			}
			// only the newest started-but-unfinished pick is still playing; older ones were cut off
			// (tab closed, station switched) and never got an end event
			if rp.Outcome == "playing" {
				if sawPlaying {
					rp.Outcome = "stopped"
				}
				sawPlaying = true
			}
			out.Recent = append(out.Recent, rp)
		}
	}
	return out, nil
}

// LikedTrack is a 👍 track in the account profile.
type LikedTrack struct {
	Track     TrackRef `json:"track"`
	Stations  []int64  `json:"stations"`
	Playlists []int64  `json:"playlists,omitempty"`
	Kept      bool     `json:"kept,omitempty"`  // liked on a station or playlist since deleted
	Loved     bool     `json:"loved,omitempty"` // 👍👍 on at least one of them
}

// AccountInsight is the account page's data.
type AccountInsight struct {
	Adjust        []store.Override             `json:"adjust"`
	BannedArtists []string                     `json:"banned_artists"`
	BannedSongs   []TrackRef                   `json:"banned_songs"`
	Liked         []LikedTrack                 `json:"liked"`
	Stations      map[int64]store.StationStats `json:"stations"`
}

// LikedRecordings is the account's like on each recording (library.Group): 1 👍, 2 👍👍, from any station, playlist
// or kept like, so a playlist shows a song as liked wherever the like was given and from whichever release.
func (e *Engine) LikedRecordings(ctx context.Context, userID int64) (map[int32]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lib == nil {
		return nil, ErrNoLibrary
	}
	a, err := e.account(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := map[int32]float32{}
	for i := range a.Liked {
		g := e.lib.Group[i]
		v := float32(1)
		if a.Loved[i] {
			v = LoveVote
		}
		out[g] = max(out[g], v)
	}
	return out, nil
}

// ClearLike takes a like off the account everywhere it stands: an unvote on every station and playlist that likes
// the recording (any release of it), and its kept likes. A playlist's 👍 is the account's, so clearing it there
// clears it for good, as the account page's Remove like does.
func (e *Engine) ClearLike(ctx context.Context, userID int64, trackID string) error {
	lib := e.Library()
	if lib == nil {
		return ErrNoLibrary
	}
	t, ok := lib.ByID[trackID]
	if !ok {
		return nil
	}
	votes, err := e.store.UserVoteEvents(ctx, userID)
	if err != nil {
		return err
	}
	type key struct {
		station, playlist int64
		track             string
	}
	latest := map[key]string{}
	for _, v := range votes {
		latest[key{v.StationID, v.PlaylistID, v.TrackID}] = v.Type
	}
	var stationEvs, playlistEvs []store.Event
	kept := map[string]bool{}
	for k, typ := range latest {
		i, ok := lib.ByID[k.track]
		if !ok || lib.Group[i] != lib.Group[t] || (typ != "up" && typ != "love") {
			continue
		}
		switch {
		case k.station != 0:
			stationEvs = append(stationEvs, store.Event{StationID: k.station, UserID: userID, TrackID: k.track, Type: "unvote"})
		case k.playlist != 0:
			playlistEvs = append(playlistEvs, store.Event{PlaylistID: k.playlist, UserID: userID, TrackID: k.track, Type: "unvote"})
		default:
			kept[k.track] = true
		}
	}
	if len(stationEvs) > 0 {
		if err := e.Record(ctx, stationEvs); err != nil {
			return err
		}
	}
	if len(playlistEvs) > 0 {
		if err := e.store.AddPlaylistEvents(ctx, playlistEvs); err != nil {
			return err
		}
	}
	for tr := range kept {
		if err := e.store.DeleteKeptLike(ctx, userID, tr); err != nil {
			return err
		}
	}
	e.ForgetAccount(userID)
	return nil
}

// AccountInsight snapshots a user's account layer.
func (e *Engine) AccountInsight(ctx context.Context, userID int64) (AccountInsight, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lib == nil {
		return AccountInsight{}, ErrNoLibrary
	}
	a, err := e.account(ctx, userID)
	if err != nil {
		return AccountInsight{}, err
	}
	out := AccountInsight{Adjust: []store.Override{}, BannedArtists: []string{}, BannedSongs: []TrackRef{}, Liked: []LikedTrack{}}
	for _, o := range a.Overrides {
		switch o.Kind {
		case "artist_adjust":
			out.Adjust = append(out.Adjust, o)
		case "ban_artist":
			out.BannedArtists = append(out.BannedArtists, o.Target)
		case "ban_song":
			if i, ok := e.lib.ByID[o.Target]; ok {
				out.BannedSongs = append(out.BannedSongs, ref(e.lib, i))
			}
		}
	}
	for i, sts := range a.Liked {
		out.Liked = append(out.Liked, LikedTrack{ref(e.lib, i), sts, a.InPlaylists[i], a.Kept[i], a.Loved[i]})
	}
	sort.Slice(out.Liked, func(i, j int) bool {
		if out.Liked[i].Track.Artist != out.Liked[j].Track.Artist {
			return out.Liked[i].Track.Artist < out.Liked[j].Track.Artist
		}
		return out.Liked[i].Track.Title < out.Liked[j].Track.Title
	})
	out.Stations, err = e.store.UserStationStats(ctx, userID)
	return out, err
}

// ForgetAccount drops a user's cached account layer, after a station or playlist (and its votes) went away.
func (e *Engine) ForgetAccount(userID int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.accounts, userID)
}

// ForgetUser drops a deleted user's cached account and station states.
func (e *Engine) ForgetUser(userID int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.accounts, userID)
	for id, s := range e.states {
		if s.station.UserID == userID {
			delete(e.states, id)
		}
	}
}

// Simulation builds a fresh, uncached state for a station (its real events and account layer) for
// offline experiments: picks made on it are never logged. See `ai-player simulate`.
func (e *Engine) Simulation(ctx context.Context, st store.Station, p Params) (*State, *Account, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lib == nil {
		return nil, nil, ErrNoLibrary
	}
	acct, err := e.account(ctx, st.UserID)
	if err != nil {
		return nil, nil, err
	}
	if p.UpSelf != DefaultParams().UpSelf { // the account profile under the variant's up_self
		votes, err := e.store.UserVoteEvents(ctx, st.UserID)
		if err != nil {
			return nil, nil, err
		}
		acct = buildAccountCols(e.lib, st.UserID, acct.Overrides, votes, nil, p.UpSelf)
	}
	evs, err := e.store.StationHistory(ctx, st.ID, time.Now().Add(-historyHorizon).UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, nil, err
	}
	s, err := newState(e.lib, st, evs, p)
	return s, acct, err
}

// Lib exposes the state's library (for simulation output).
func (s *State) Lib() *library.Library { return s.lib }
