package radio

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// Stats is the Account page's "Your listening": the last week and the last month, and a few artists missing from
// the library that this account might like.
type Stats struct {
	Week        Period         `json:"week"`
	Month       Period         `json:"month"`
	Suggestions []Suggestion   `json:"suggestions"`
	Hidden      []store.Hidden `json:"hidden"` // suggestions the account said "not interested" to
	GraphReady  bool           `json:"graph_ready"`
}

// Period is an account's listening over the last Days days, on stations, playlists and the queue.
type Period struct {
	Days       int          `json:"days"`
	Plays      int          `json:"plays"`   // tracks started
	Seconds    float64      `json:"seconds"` // listened: where each track ended or was skipped
	Ups        int          `json:"ups"`
	Downs      int          `json:"downs"`
	Skips      int          `json:"skips"`
	Artists    int          `json:"artists"` // different artists started
	TopArtists []NamedPlays `json:"top_artists"`
	Sources    []NamedPlays `json:"sources"` // stations and playlists, most played first
}

// NamedPlays is one row of a most-played list.
type NamedPlays struct {
	Name  string `json:"name"`
	Plays int    `json:"plays"`
}

// Suggestion is an artist we don't have that listeners link to what the account likes.
type Suggestion struct {
	Name  string   `json:"name"`
	MBID  string   `json:"mbid,omitempty"`
	Via   []string `json:"via"`   // the library artists it is most strongly linked from, for this account
	Links int      `json:"links"` // how many library artists link to it
}

const (
	statsTasteDays = 90 // plays and skips that count toward taste
	maxSuggestions = 6
	maxTopArtists  = 5
)

// taste is how much one library artist speaks for an account's taste.
type taste struct{ ups, downs, plays, skips int }

// Stats gathers u's listening and suggested artists as of now.
func (e *Engine) Stats(ctx context.Context, u store.User, now time.Time) (Stats, error) {
	out := Stats{Week: Period{Days: 7}, Month: Period{Days: 30}, Suggestions: []Suggestion{}}
	lib := e.Library()
	if lib == nil {
		return out, ErrNoLibrary
	}
	from := now.AddDate(0, 0, -statsTasteDays).UTC().Format(time.RFC3339Nano)
	evs, err := e.store.UserEvents(ctx, u.ID, from)
	if err != nil {
		return out, err
	}
	pevs, err := e.store.UserPlaylistEvents(ctx, u.ID, from)
	if err != nil {
		return out, err
	}
	stations, err := e.store.Stations(ctx, u.ID)
	if err != nil {
		return out, err
	}
	playlists, err := e.store.Playlists(ctx, u.ID)
	if err != nil {
		return out, err
	}
	stationName := map[int64]string{}
	for _, st := range stations {
		stationName[st.ID] = st.Name
	}
	playlistName := map[int64]string{}
	for _, p := range playlists {
		playlistName[p.ID] = p.Name
	}
	source := func(ev store.Event) string {
		if ev.StationID != 0 {
			return stationName[ev.StationID]
		}
		if n, ok := playlistName[ev.PlaylistID]; ok {
			return n
		}
		return "Queue" // Playlists leaves the queue out
	}
	artistOf := func(trackID string) (string, bool) {
		i, ok := lib.ByID[trackID]
		if !ok {
			return "", false
		}
		return lib.Tracks[i].Artist, true
	}

	tastes := map[string]*taste{}
	tasteOf := func(name string) *taste {
		t := tastes[name]
		if t == nil {
			t = &taste{}
			tastes[name] = t
		}
		return t
	}
	periods := []*Period{&out.Week, &out.Month}
	starts := make([]string, len(periods))
	tops := make([]map[string]int, len(periods))
	srcs := make([]map[string]int, len(periods))
	for k, p := range periods {
		starts[k] = now.AddDate(0, 0, -p.Days).UTC().Format(time.RFC3339Nano)
		tops[k], srcs[k] = map[string]int{}, map[string]int{}
	}
	for _, ev := range append(evs, pevs...) {
		name, known := artistOf(ev.TrackID)
		switch ev.Type {
		case "play_end":
			if known {
				tasteOf(name).plays++
			}
		case "skip":
			if known {
				tasteOf(name).skips++
			}
		}
		for k, p := range periods {
			if ev.TS < starts[k] {
				continue
			}
			switch ev.Type {
			case "play_start":
				p.Plays++
				if n := source(ev); n != "" {
					srcs[k][n]++
				}
				if known {
					tops[k][name]++
				}
			case "skip":
				p.Skips++
			case "up", "love":
				p.Ups++
			case "down":
				p.Downs++
			}
			if (ev.Type == "play_end" || ev.Type == "skip") && ev.Pos != nil && *ev.Pos > 0 {
				p.Seconds += *ev.Pos
			}
		}
	}
	for k, p := range periods {
		p.Artists = len(tops[k])
		p.TopArtists = ranked(tops[k], maxTopArtists)
		p.Sources = ranked(srcs[k], 0)
	}

	// taste: current votes (the last up/down/unvote per station or playlist and track), every source, all time
	votes, err := e.store.UserVoteEvents(ctx, u.ID)
	if err != nil {
		return out, err
	}
	type key struct {
		st, pl int64
		tr     string
	}
	cur := map[key]string{}
	for _, ev := range votes {
		cur[key{ev.StationID, ev.PlaylistID, ev.TrackID}] = ev.Type
	}
	for k, v := range cur {
		if name, ok := artistOf(k.tr); ok {
			switch v {
			case "up", "love":
				tasteOf(name).ups++
			case "down":
				tasteOf(name).downs++
			}
		}
	}
	seeds := map[string]bool{}
	for _, st := range stations {
		for _, sd := range st.Seeds {
			seeds[strings.ToLower(strings.TrimSpace(sd))] = true
		}
	}
	banned := map[string]bool{}
	ovs, err := e.store.Overrides(ctx, u.ID)
	if err != nil {
		return out, err
	}
	for _, o := range ovs {
		if o.Kind == "ban_artist" {
			banned[strings.ToLower(o.Target)] = true
		}
	}
	if out.Hidden, err = e.store.HiddenSuggestions(ctx, u.ID); err != nil {
		return out, err
	}
	hidden := map[string]bool{}
	for _, h := range out.Hidden {
		hidden[normName(h.Name)] = true
	}
	if lib.Graph != nil {
		out.GraphReady = true
		w := tasteWeights(lib, tastes, seeds, banned)
		out.Suggestions = suggest(lib.Graph, lib.Artists, w, hidden, maxSuggestions)
	}
	return out, nil
}

func ranked(m map[string]int, limit int) []NamedPlays {
	out := make([]NamedPlays, 0, len(m))
	for n, c := range m {
		out = append(out, NamedPlays{n, c})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Plays > out[j].Plays || (out[i].Plays == out[j].Plays && out[i].Name < out[j].Name)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// baseTaste is what a library artist counts for with no votes or plays: a little, since the family chose it.
const baseTaste = 0.25

// tasteWeights says, per library artist, how much it speaks for the account's taste: seeds, likes and tracks
// played through count more; bans and net dislikes count nothing. (The weekly digest's rule, 2026-11.)
func tasteWeights(lib *library.Library, tastes map[string]*taste, seeds, banned map[string]bool) []float64 {
	w := make([]float64, len(lib.Artists))
	for a, name := range lib.Artists {
		k := strings.ToLower(name)
		if banned[k] {
			continue
		}
		t := tastes[name]
		if t == nil {
			t = &taste{}
		}
		if t.downs >= 2 && t.downs > t.ups {
			continue
		}
		// seeds count, but not so much that their genre's household names crowd out closer, smaller bands
		v := baseTaste - 0.5*float64(t.downs) + 0.5*float64(min(t.ups, 4))
		if seeds[k] {
			v += 0.5
		}
		if t.plays >= 3 && t.plays > t.skips {
			v += 0.25
		}
		w[a] = max(v, 0)
	}
	return w
}

// suggest ranks artists outside the library by the strength of their three strongest links to the account's
// taste, damped for hubs much of the library links to (the genre's household names): score = mean of the top
// three / (1 + links/20). One weak link is noise, and a suggestion needs at least one link from an artist the
// account itself chose, liked or played through, not only from the library at large.
func suggest(g *library.Graph, artists []string, w []float64, hidden map[string]bool, limit int) []Suggestion {
	type link struct {
		w    float64
		from int
	}
	type cand struct {
		name, mbid string
		best       float64 // the strongest link's: its spelling of the name is the one shown
		links      []link
	}
	cands := map[string]*cand{}
	for a, es := range g.Outside {
		if a >= len(w) || w[a] <= 0 {
			continue
		}
		for _, e := range es {
			k := normName(e.Name)
			if k == "" || hidden[k] {
				continue
			}
			c := cands[k]
			if c == nil {
				c = &cand{}
				cands[k] = c
			}
			if c.mbid == "" {
				c.mbid = e.MBID
			}
			l := link{float64(e.W) * w[a], a}
			if l.w > c.best {
				c.name, c.best = e.Name, l.w
			}
			c.links = append(c.links, l)
		}
	}
	type scored struct {
		s     Suggestion
		score float64
	}
	var out []scored
	for _, c := range cands {
		sort.Slice(c.links, func(i, j int) bool {
			return c.links[i].w > c.links[j].w || (c.links[i].w == c.links[j].w && c.links[i].from < c.links[j].from)
		})
		if len(c.links) < 2 && c.links[0].w < 0.6 {
			continue
		}
		top := c.links[:min(3, len(c.links))]
		sum, personal := 0.0, false
		via := make([]string, 0, len(top))
		for _, l := range top {
			sum += l.w
			via = append(via, artists[l.from])
			if w[l.from] > baseTaste {
				personal = true
			}
		}
		if !personal {
			continue
		}
		out = append(out, scored{Suggestion{c.name, c.mbid, via, len(c.links)}, sum / 3 / (1 + float64(len(c.links))/20)})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].score > out[j].score || (out[i].score == out[j].score && out[i].s.Name < out[j].s.Name)
	})
	res := make([]Suggestion, 0, limit)
	for _, s := range out {
		if len(res) == limit {
			break
		}
		res = append(res, s.s)
	}
	return res
}

// normName is a comparison key for artist names: case, punctuation and a leading "the" don't matter.
func normName(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(r)
			space = false
		} else {
			space = true
		}
	}
	return strings.TrimPrefix(b.String(), "the ")
}
