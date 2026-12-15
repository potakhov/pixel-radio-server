package radio

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

func TestStats(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	uid, err := st.CreateUser(ctx, "alex", "x", true)
	if err != nil {
		t.Fatal(err)
	}
	station, err := st.CreateStation(ctx, store.Station{UserID: uid, Name: "Doom", Seeds: []string{"Artist 00", "Artist 01"}, Knobs: store.DefaultKnobs()})
	if err != nil {
		t.Fatal(err)
	}
	pl, err := st.CreatePlaylist(ctx, uid, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(st, nil)
	lib := synthLibrary(t, 24)
	if err := lib.AttachGraph([]byte(`{"version":1,"built_at":"now","edges":[
		{"from":"Artist 05","to":"Outside One","in_library":false,"mbid":"m1","w":0.9},
		{"from":"Artist 00","to":"outside one","in_library":false,"w":0.7},
		{"from":"Artist 05","to":"Lone Weak","in_library":false,"w":0.4},
		{"from":"Artist 12","to":"Library Only","in_library":false,"w":0.9},
		{"from":"Artist 13","to":"Library Only","in_library":false,"w":0.9},
		{"from":"Artist 07","to":"Disliked Link","in_library":false,"w":0.9},
		{"from":"Artist 05","to":"Hidden Band","in_library":false,"w":0.9},
		{"from":"Artist 01","to":"Hidden Band","in_library":false,"w":0.9}]}`)); err != nil {
		t.Fatal(err)
	}
	e.SetLibrary(lib)

	now := time.Now()
	ts := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339Nano) }
	pos := func(v float64) *float64 { return &v }
	ev := func(typ, track string, ago time.Duration, p *float64) store.Event {
		return store.Event{StationID: station.ID, UserID: uid, TrackID: track, Type: typ, Pos: p, TS: ts(ago)}
	}
	day := 24 * time.Hour
	evs := []store.Event{
		ev("play_start", "a05-t01", 2*day, nil), ev("play_end", "a05-t01", 2*day, pos(200)),
		ev("up", "a05-t01", 2*day, nil),
		ev("play_start", "a05-t02", day, nil), ev("skip", "a05-t02", day, pos(12)),
		ev("down", "a07-t03", day, nil), ev("down", "a07-t04", day, nil), // two dislikes: Artist 07 speaks for nothing
		ev("up", "a09-t00", 3*day, nil), ev("unvote", "a09-t00", 2*day, nil), // withdrawn: no longer a like
		ev("play_start", "a06-t00", 20*day, nil), ev("play_end", "a06-t00", 20*day, pos(201)), // in the month, not the week
		ev("play_start", "a06-t01", 60*day, nil), // older than a month
	}
	if err := st.AddEvents(ctx, evs); err != nil {
		t.Fatal(err)
	}
	if err := st.AddPlaylistEvents(ctx, []store.Event{
		{PlaylistID: pl.ID, UserID: uid, TrackID: "a03-t00", Type: "play_start", TS: ts(3 * day)},
		{PlaylistID: pl.ID, UserID: uid, TrackID: "a03-t00", Type: "play_end", Pos: pos(100), TS: ts(3 * day)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.HideSuggestion(ctx, uid, store.Hidden{Name: "The Hidden Band"}); err != nil {
		t.Fatal(err)
	}

	s, err := e.Stats(ctx, store.User{ID: uid, Name: "alex"}, now)
	if err != nil {
		t.Fatal(err)
	}
	w := s.Week
	// likes given this week count, even the one later withdrawn
	if w.Plays != 3 || w.Skips != 1 || w.Ups != 2 || w.Downs != 2 || w.Seconds != 312 || w.Artists != 2 {
		t.Fatalf("week: %+v", w)
	}
	if fmt.Sprint(w.TopArtists) != "[{Artist 05 2} {Artist 03 1}]" || fmt.Sprint(w.Sources) != "[{Doom 2} {Drive 1}]" {
		t.Fatalf("week lists: %v %v", w.TopArtists, w.Sources)
	}
	if m := s.Month; m.Plays != 4 || m.Seconds != 513 || m.Days != 30 {
		t.Fatalf("month: %+v", m)
	}
	// Outside One: two links, one from a liked artist (whose MBID it keeps, whichever spelling came first).
	// Lone Weak: one weak link. Library Only: linked only from artists the account never chose, liked or played.
	// Disliked Link: only from a disliked artist. Hidden Band: hidden, under another spelling.
	if len(s.Suggestions) != 1 || s.Suggestions[0].Name != "Outside One" || s.Suggestions[0].MBID != "m1" ||
		fmt.Sprint(s.Suggestions[0].Via) != "[Artist 05 Artist 00]" || s.Suggestions[0].Links != 2 {
		t.Fatalf("suggestions: %+v", s.Suggestions)
	}
	if !s.GraphReady || len(s.Hidden) != 1 || s.Hidden[0].Name != "The Hidden Band" {
		t.Fatalf("graph %v hidden %+v", s.GraphReady, s.Hidden)
	}
}

// Hubs that much of the library links to rank below a band linked as strongly from fewer artists.
func TestSuggestDampsHubs(t *testing.T) {
	g := &library.Graph{Outside: make([][]library.OutsideEdge, 30)}
	w := make([]float64, 30)
	names := make([]string, 30)
	for a := range 30 {
		names[a] = fmt.Sprintf("A%02d", a)
		w[a] = 1
		g.Outside[a] = append(g.Outside[a], library.OutsideEdge{Name: "Hub", W: 0.9})
	}
	g.Outside[0] = append(g.Outside[0], library.OutsideEdge{Name: "Niche", W: 0.9})
	g.Outside[1] = append(g.Outside[1], library.OutsideEdge{Name: "Niche", W: 0.9})
	g.Outside[2] = append(g.Outside[2], library.OutsideEdge{Name: "Niche", W: 0.8})
	got := suggest(g, names, w, nil, 5)
	if len(got) != 2 || got[0].Name != "Niche" || got[1].Name != "Hub" || got[1].Links != 30 {
		t.Fatalf("%+v", got)
	}
}

func TestNormName(t *testing.T) {
	for in, want := range map[string]string{"The Gathering": "gathering", "  AC/DC ": "ac dc", "Sólstafir": "sólstafir", "": ""} {
		if got := normName(in); got != want {
			t.Errorf("normName(%q) = %q, want %q", in, got, want)
		}
	}
}
