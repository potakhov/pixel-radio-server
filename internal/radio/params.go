package radio

import "math"

// Params are the recommender's tunable weights. Production plays with DefaultParams; the replay
// (replay.go) scores a station's logged picks under other values to judge a change against real votes.
type Params struct {
	// base: similarity to the seeds
	WSeed   float64 `json:"w_seed"`
	WArtist float64 `json:"w_artist"`
	WStyle  float64 `json:"w_style"`

	// Votes act at three ranges: the voted song itself (every release), a light lean on its
	// artist, and the tracks that sound like it. The sound terms go through a kernel: below the floor a
	// cosine counts 0, above it rescales to 0..1, so a floor keeps a vote to near neighbours instead of
	// the whole album and artist (in this library same-album tracks sit at a median cosine of 0.79,
	// same-artist 0.40, other artists −0.03). Floor 0 is the raw cosine.
	WSongUp    float64 `json:"w_song_up"`
	WSongDown  float64 `json:"w_song_down"`
	ArtistLean float64 `json:"artist_lean"` // artist adjustment from net votes: ArtistLean·tanh(net/2)
	WUp        float64 `json:"w_up"`        // mean of the 3 best kernel similarities to 👍 tracks
	UpFloor    float64 `json:"up_floor"`
	WDown      float64 `json:"w_down"` // best kernel similarity to a 👎 (early skips count half)
	DownFloor  float64 `json:"down_floor"`
	// How much a 👍 track's own vote counts in its own sound terms (the station's and the account profile's).
	// At 1 a liked song matches itself perfectly on top of its song term, and with the sharp TrackTau it wins
	// its artist nearly every time; 0 leaves it out, so it scores by its song term and its neighbours.
	UpSelf float64 `json:"up_self"`

	// A full play is a weak 👍 of this weight, in the sound term only: it doesn't touch the song's own term,
	// the artist lean or the liked-artist pool, so artists played a lot don't feed on themselves.
	WPlayed float64 `json:"w_played"`
	// Votes fade with listening: a vote's weight halves every VoteHalfLife plays on the station,
	// down to VoteFloor, so a station can drift with mood but keeps what made it. It applies to the sound terms
	// and the artist lean; a song's own vote never fades. 0 turns fading off.
	VoteHalfLife float64 `json:"vote_half_life"`
	VoteFloor    float64 `json:"vote_floor"`

	WUser   float64 `json:"w_user"`   // account-wide 👍 profile: a weak pull shared by all of a user's stations
	WAdj    float64 `json:"w_adj"`    // per unit of artist adjustment (-1..1)
	SeedAdj float64 `json:"seed_adj"` // seed bucket: weight × 2^(SeedAdj·adj)
	Fatigue float64 `json:"fatigue"`  // an artist's odds per play in the last fatigueWindow picks
	// A song's odds within its artist per pick of it on the station in the last SongFatigueDays (any release),
	// past the 72-hour cooldown, so an artist's few best songs don't come back every time it does. 0 or 1: off.
	SongFatigue     float64 `json:"song_fatigue"`
	SongFatigueDays float64 `json:"song_fatigue_days"`

	// explore pool (explorePool) and the softmax temperatures
	ExploreMarginMin  float64 `json:"explore_margin_min"`
	ExploreMarginSpan float64 `json:"explore_margin_span"`
	ExploreMinPool    int     `json:"explore_min_pool"`
	ExploreTauMin     float64 `json:"explore_tau_min"`
	ExploreTauSpan    float64 `json:"explore_tau_span"`
	TrackTau          float64 `json:"track_tau"`

	// Wild cards: artists that listeners link to the seeds or to liked artists (analyzer/graph.py), outside
	// the sound-based pool. Share of the non-seed picks: WildMin at adventure 0 to WildMax at 1.
	WildMin     float64 `json:"wild_min"`
	WildMax     float64 `json:"wild_max"`
	WildFloor   float64 `json:"wild_floor"`   // weakest link that still qualifies
	WildHop2    float64 `json:"wild_hop2"`    // a two-step link counts this much of the product of its edges
	WildLiked   float64 `json:"wild_liked"`   // a liked artist counts as a source this much of a seed
	WildTau     float64 `json:"wild_tau"`     // softmax temperature over sound score among wild cards
	WildFatigue float64 `json:"wild_fatigue"` // a wild-card artist's odds per play in the fatigue window

	// Station knobs, for a replay only: nil keeps the station's own.
	Adventure *float64 `json:"adventure,omitempty"`
	SeedShare *float64 `json:"seed_share,omitempty"`
}

// DefaultParams are production's weights.
func DefaultParams() Params {
	p := LegacyParams()
	// votes split by range (2026-11-06): heavy on the song, light on the artist, near neighbours only for 👎
	p.WSongUp, p.WSongDown, p.ArtistLean = 0.06, 0.5, 0.35
	p.WDown, p.DownFloor = 0.4, 0.75
	// full plays and fading (2026-11-07): inside the noise on one evening's votes (net 1.02 for full plays);
	// fading at 400 plays (about nine evenings) only starts to tell after a week; judge it then with -sweep
	p.WPlayed, p.VoteHalfLife, p.VoteFloor = 0.25, 400, 0.25
	// repeats (2026-11-09): liked songs came back on 17% of simulated picks (Doom and Gloom, 900 picks over 12
	// days), 47% heard before; without the self-match and with song fatigue, 10% and 20%, as many artists
	p.UpSelf, p.SongFatigue, p.SongFatigueDays = 0, 0.3, 21
	return p
}

// LegacyParams are the weights before votes were split by range (until 2026-11-06): a vote acted only
// through raw sound similarity, so a 👎 cost the rest of its album about −0.47.
func LegacyParams() Params {
	return Params{
		WSeed: 0.55, WArtist: 0.20, WStyle: 0.25,
		WUp: 0.5, WDown: 0.6,
		UpSelf: 1, WUser: 0.1, WAdj: 0.08, SeedAdj: 2.0, Fatigue: 0.5,
		ExploreMarginMin: 0.08, ExploreMarginSpan: 0.18, ExploreMinPool: 16,
		ExploreTauMin: 0.02, ExploreTauSpan: 0.10, TrackTau: 0.03,
		WildMin: 0.05, WildMax: 0.20, WildFloor: 0.15, WildHop2: 0.6, WildLiked: 0.8, WildTau: 0.08, WildFatigue: 0.25,
	}
}

// kernel maps a cosine to a vote's reach: the raw cosine at floor 0, else 0 below the floor and 0..1 above.
func kernel(c float32, floor float64) float32 {
	if floor <= 0 {
		return c
	}
	if v := (float64(c) - floor) / (1 - floor); v > 0 {
		return float32(v)
	}
	return 0
}

// lean is the artist adjustment a station's net votes on that artist add (net: +1 per 👍, −1 per 👎, −0.5 per
// early skip): one vote moves it ±0.46·ArtistLean, three ±0.91·ArtistLean.
func (p Params) lean(net float32) float64 {
	if net == 0 || p.ArtistLean == 0 {
		return 0
	}
	return p.ArtistLean * math.Tanh(float64(net)/2)
}

// fadeStep: the vote terms are rebuilt as votes fade once per this many plays, not after every one.
const fadeStep = 10

// fade is the weight left on a vote cast at play count `at`, with the station now at `now` plays (in
// fadeStep steps, so the vote terms only need rebuilding once a step).
func (p Params) fade(at, now int) float32 { return p.fadeTo(at, now, p.VoteFloor) }

// fadeTo is fade with another floor (full plays fade out completely: floor 0).
func (p Params) fadeTo(at, now int, floor float64) float32 {
	if p.VoteHalfLife <= 0 {
		return 1
	}
	age := now - now%fadeStep - at
	if age <= 0 {
		return 1
	}
	return float32(math.Max(floor, math.Exp2(-float64(age)/p.VoteHalfLife)))
}

// maxPlayed: only this many of the latest full plays count, which bounds the cost of the 👍 term.
const maxPlayed = 150
