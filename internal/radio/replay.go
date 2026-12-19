package radio

import (
	"context"
	"errors"
	"math"
	"sort"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/store"
)

// Replay judges weights against what a listener actually did. It walks a station's
// log in order and, at every logged pick that got a verdict, rebuilds the state as it was just before
// that pick (the station's votes, bans and history so far, the account's 👍 profile so far) and asks each
// variant how likely it was to pick that track. A change that raises the odds of the tracks you went on to
// 👍, and lowers those of the ones you 👎 or skipped early, would have played more of what you wanted.
//
// What it can't see: tracks added to the library after a pick compete in the replay as if they had been
// there, account overrides are taken as they are now, and only tracks the station actually picked are
// judged (a variant can't be credited for a song it would have found that the old weights never offered).

// Verdicts a pick can get, from the events that follow it.
const (
	VerdictUp        = "up"         // 👍
	VerdictDown      = "down"       // 👎
	VerdictEarlySkip = "early_skip" // skipped before 30 s
	VerdictPlayed    = "played"     // played through, no vote
)

// ReplayVariant is one set of weights to replay; the first of a replay is the baseline.
type ReplayVariant struct {
	Name   string `json:"name"`
	Params Params `json:"params"`
}

// ReplayPick is one judged pick.
type ReplayPick struct {
	Track   TrackRef  `json:"track"`
	At      string    `json:"at"`
	Verdict string    `json:"verdict"`
	Prob    []float64 `json:"prob"` // per variant: the chance of this pick
	Rank    []int     `json:"rank"` // per variant: 1 + the number of tracks more likely than it
}

// ReplayClass sums up one verdict.
type ReplayClass struct {
	Verdict    string    `json:"verdict"`
	N          int       `json:"n"`
	Ratio      []float64 `json:"ratio"`       // per variant: geometric mean of its odds over the baseline's
	MedianRank []int     `json:"median_rank"` // per variant
}

// ReplayReport is the result of a replay.
type ReplayReport struct {
	Station  string          `json:"station"`
	Variants []ReplayVariant `json:"variants"`
	Classes  []ReplayClass   `json:"classes"`
	// Net, per variant: how much more it favors the tracks you 👍 than the rest you heard (played through,
	// skipped, 👎): the 👍 ratio over the others' ratio, as geometric means. 1 is no change, above 1 better.
	// A change that only sharpens the odds lifts every pick the station made and nets out near 1.
	Net []float64 `json:"net"`
	// Noise, per variant: the factor within which Net is indistinguishable from 1 (about 95%, from the
	// spread of the per-pick ratios). With a dozen votes it is wide; trust a Net outside it.
	Noise   []float64    `json:"noise"`
	Picks   []ReplayPick `json:"picks"`
	Logged  int          `json:"logged"` // picks in the log
	Judged  int          `json:"judged"`
	Unknown int          `json:"unknown"` // judged picks whose track has left the library
	// Missed counts judged picks the baseline gives no chance at all: the log was made under other weights,
	// knobs or library, so the replay can't reproduce that moment. Few is good.
	Missed int    `json:"missed"`
	Since  string `json:"since"`
	TookMS int64  `json:"took_ms"`
}

// probFloor stands in for a zero chance in the ratios, so one impossible pick costs ×10⁻⁶, not infinity.
const probFloor = 1e-9

// ErrNothingToReplay means the station has no picks with a verdict yet.
var ErrNothingToReplay = errors.New("nothing to replay yet: no pick on this station has a 👍, 👎, skip or full play")

// Replay replays a station's log since the given time under each variant (the first is the baseline).
func (e *Engine) Replay(ctx context.Context, st store.Station, variants []ReplayVariant, since time.Time) (ReplayReport, error) {
	t0 := time.Now()
	if len(variants) == 0 {
		return ReplayReport{}, errors.New("no variants to replay")
	}
	lib := e.Library()
	if lib == nil {
		return ReplayReport{}, ErrNoLibrary
	}
	evs, err := e.store.Events(ctx, st.ID, since.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return ReplayReport{}, err
	}
	userVotes, err := e.store.UserVoteEvents(ctx, st.UserID)
	if err != nil {
		return ReplayReport{}, err
	}
	ovs, err := e.store.Overrides(ctx, st.UserID)
	if err != nil {
		return ReplayReport{}, err
	}

	cols := newSimCols()
	states := make([]*State, len(variants))
	for k, v := range variants {
		if k == 0 {
			states[0], err = newState(lib, st, nil, v.Params)
			if err != nil {
				return ReplayReport{}, err
			}
		} else {
			states[k] = states[0].withParams(v.Params)
		}
		states[k].cols, states[k].ownCols = cols, false
	}

	verdicts := judge(evs)
	rep := ReplayReport{Station: st.Name, Variants: variants, Picks: []ReplayPick{}, Since: since.UTC().Format(time.RFC3339)}
	voteTimes := make([]time.Time, len(userVotes))
	for k, v := range userVotes {
		voteTimes[k], _ = time.Parse(time.RFC3339Nano, v.TS)
	}
	// the account's 👍 profile depends on a variant's up_self: one per distinct value
	accts := map[float64]*Account{}
	accountVotes := -1
	for k, ev := range evs {
		if ev.Type == "pick" {
			rep.Logged++
		}
		verdict, judged := verdicts[k]
		if ev.Type != "pick" || !judged {
			for _, s := range states {
				s.Apply(ev)
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return ReplayReport{}, err
		}
		rep.Judged++
		idx, known := lib.ByID[ev.TrackID]
		if !known {
			rep.Unknown++
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, ev.TS)
		// the account's 👍 profile as it stood: every vote on any station before this pick
		n := sort.Search(len(voteTimes), func(i int) bool { return !voteTimes[i].Before(at) })
		if n != accountVotes {
			clear(accts)
			accountVotes = n
		}
		p := ReplayPick{Track: ref(lib, idx), At: ev.TS, Verdict: verdict}
		for _, s := range states {
			acct := accts[s.p.UpSelf]
			if acct == nil {
				acct = buildAccountCols(lib, st.UserID, ovs, userVotes[:n], cols, s.p.UpSelf)
				accts[s.p.UpSelf] = acct
			}
			probs := s.PickProbs(at, acct)
			rank := 1
			for _, q := range probs {
				if q > probs[idx] {
					rank++
				}
			}
			p.Prob, p.Rank = append(p.Prob, probs[idx]), append(p.Rank, rank)
		}
		if p.Prob[0] == 0 {
			rep.Missed++
		}
		rep.Picks = append(rep.Picks, p)
		for _, s := range states {
			s.Apply(ev)
		}
	}
	if len(rep.Picks) == 0 {
		return rep, ErrNothingToReplay
	}
	rep.Classes, rep.Net, rep.Noise = summarize(rep.Picks, len(variants))
	rep.TookMS = time.Since(t0).Milliseconds()
	return rep, nil
}

// judge gives each pick event (by index into evs) the verdict of the events that follow it: a 👍 or 👎 on the
// track before its next pick (the latest vote stands; an unvote withdraws it), else how its play ended. Late
// skips and picks that never played get none.
func judge(evs []store.Event) map[int]string {
	lastPick := map[string]int{}
	vote, play := map[int]string{}, map[int]string{}
	for k, ev := range evs {
		if ev.Type == "pick" {
			lastPick[ev.TrackID] = k
			continue
		}
		if ev.Type == "local_pick" {
			// played from a phone's cache while offline: the recommender didn't choose it, so its outcome judges nothing
			delete(lastPick, ev.TrackID)
			continue
		}
		pk, ok := lastPick[ev.TrackID]
		if !ok {
			continue
		}
		switch ev.Type {
		case "up", "love":
			vote[pk] = VerdictUp
		case "down":
			vote[pk] = VerdictDown
		case "unvote":
			delete(vote, pk)
		case "skip":
			if _, done := play[pk]; !done {
				if ev.Pos != nil && *ev.Pos < earlySkip {
					play[pk] = VerdictEarlySkip
				} else {
					play[pk] = "" // a late skip: neutral
				}
			}
		case "play_end":
			if _, done := play[pk]; !done {
				play[pk] = VerdictPlayed
			}
		}
	}
	out := map[int]string{}
	for k, v := range play {
		if v != "" {
			out[k] = v
		}
	}
	for k, v := range vote {
		out[k] = v
	}
	return out
}

func summarize(picks []ReplayPick, nv int) ([]ReplayClass, []float64, []float64) {
	logr := func(p ReplayPick, v int) float64 {
		return math.Log(math.Max(p.Prob[v], probFloor) / math.Max(p.Prob[0], probFloor))
	}
	var classes []ReplayClass
	for _, verdict := range []string{VerdictUp, VerdictDown, VerdictEarlySkip, VerdictPlayed} {
		c := ReplayClass{Verdict: verdict, Ratio: make([]float64, nv), MedianRank: make([]int, nv)}
		sums := make([]float64, nv)
		ranks := make([][]int, nv)
		for _, p := range picks {
			if p.Verdict != verdict {
				continue
			}
			c.N++
			for v := range nv {
				sums[v] += logr(p, v)
				ranks[v] = append(ranks[v], p.Rank[v])
			}
		}
		if c.N == 0 {
			continue
		}
		for v := range nv {
			c.Ratio[v] = math.Exp(sums[v] / float64(c.N))
			sort.Ints(ranks[v])
			c.MedianRank[v] = ranks[v][len(ranks[v])/2]
		}
		classes = append(classes, c)
	}
	// 👍 against the rest: difference of mean log ratios, with its standard error
	net, noise := make([]float64, nv), make([]float64, nv)
	for v := range nv {
		var up, rest []float64
		for _, p := range picks {
			if p.Verdict == VerdictUp {
				up = append(up, logr(p, v))
			} else {
				rest = append(rest, logr(p, v))
			}
		}
		mu, vu := meanVar(up)
		mr, vr := meanVar(rest)
		net[v] = math.Exp(mu - mr)
		se := 0.0
		if len(up) > 1 {
			se += vu / float64(len(up))
		}
		if len(rest) > 1 {
			se += vr / float64(len(rest))
		}
		noise[v] = math.Exp(1.96 * math.Sqrt(se))
	}
	return classes, net, noise
}

func meanVar(x []float64) (float64, float64) {
	if len(x) == 0 {
		return 0, 0
	}
	var m float64
	for _, v := range x {
		m += v
	}
	m /= float64(len(x))
	if len(x) < 2 {
		return m, 0
	}
	var ss float64
	for _, v := range x {
		ss += (v - m) * (v - m)
	}
	return m, ss / float64(len(x)-1)
}

// withParams is a fresh state for the same station and library under other weights, sharing the costly
// seed similarities (they don't depend on the weights). Events are not copied.
func (s *State) withParams(p Params) *State {
	c := &State{lib: s.lib, station: s.station, p: p, seeds: s.seeds, isSeed: s.isSeed, playable: s.playable,
		seedSim: s.seedSim, artistSim: s.artistSim, styleSim: s.styleSim,
		votes: map[string]float32{}, voteAt: map[string]string{}, voteN: map[string]int{}, played: map[string]int{},
		banned: map[int]bool{}, bannedSongs: map[int32]bool{},
		songBanBy: map[int32]string{}, adjust: map[int]float64{}, counts: map[int]*artistCount{},
		rng: s.rng, voteDirty: true}
	c.combineBase()
	return c
}
