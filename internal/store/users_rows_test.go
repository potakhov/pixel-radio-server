package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestUserRowsLoginAndListening(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	alex, _ := s.CreateUser(ctx, "alex", "h", true)
	idle, _ := s.CreateUser(ctx, "idle", "h", false)
	if err := s.CreateSession(ctx, "tok", alex, time.Hour, "ua", ""); err != nil {
		t.Fatal(err)
	}
	st, err := s.CreateStation(ctx, Station{UserID: alex, Name: "S", Seeds: []string{"a"}, Knobs: DefaultKnobs()})
	if err != nil {
		t.Fatal(err)
	}
	pl, err := s.CreatePlaylist(ctx, alex, "P")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	at := func(days float64) string {
		return now.Add(-time.Duration(days * 24 * float64(time.Hour))).Format(time.RFC3339Nano)
	}
	pos := func(f float64) *float64 { return &f }
	if err := s.AddEvents(ctx, []Event{
		{StationID: st.ID, UserID: alex, TrackID: "t1", Type: "play_start", TS: at(40)},
		{StationID: st.ID, UserID: alex, TrackID: "t1", Type: "play_end", Pos: pos(100), TS: at(40)},
		{StationID: st.ID, UserID: alex, TrackID: "t2", Type: "play_start", TS: at(10)},
		{StationID: st.ID, UserID: alex, TrackID: "t2", Type: "skip", Pos: pos(30), TS: at(10)},
		{StationID: st.ID, UserID: alex, TrackID: "t2", Type: "up", TS: at(10)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPlaylistEvents(ctx, []Event{
		{PlaylistID: pl.ID, UserID: alex, TrackID: "t3", Type: "play_start", TS: at(1)},
		{PlaylistID: pl.ID, UserID: alex, TrackID: "t3", Type: "play_end", Pos: pos(200), TS: at(1)},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.UserRows(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]UserRow{}
	for _, r := range rows {
		got[r.ID] = r
	}
	a, i := got[alex], got[idle]
	if a.LastLogin == "" || a.LastListened != at(1) || a.Week != (Listening{1, 200}) || a.Month != (Listening{2, 230}) || a.Stations != 1 {
		t.Fatalf("alex %+v", a)
	}
	if i.LastLogin != "" || i.LastListened != "" || i.Week != (Listening{}) || i.Month != (Listening{}) {
		t.Fatalf("idle %+v", i)
	}
}
