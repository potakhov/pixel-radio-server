package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Knobs are a station's user-facing settings.
type Knobs struct {
	Adventure float64 `json:"adventure"`  // 0..1: how far from the seeds the station roams
	SeedShare float64 `json:"seed_share"` // share of picks from the seed artists themselves
	Live      bool    `json:"live"`       // allow live recordings
}

// DefaultKnobs are what a new station starts with (tuned in phase 1).
func DefaultKnobs() Knobs { return Knobs{Adventure: 0.5, SeedShare: 0.35} }

// Station is one personal station.
type Station struct {
	ID        int64    `json:"id"`
	UserID    int64    `json:"user_id"`
	Name      string   `json:"name"`
	Seeds     []string `json:"seeds"`
	Knobs     Knobs    `json:"knobs"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
}

// CreateStation adds a station for a user.
func (s *Store) CreateStation(ctx context.Context, st Station) (Station, error) {
	seeds, _ := json.Marshal(st.Seeds)
	knobs, _ := json.Marshal(st.Knobs)
	ts := now()
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO stations(user_id, name, seeds, knobs, created_at, updated_at) VALUES (?,?,?,?,?,?)",
		st.UserID, st.Name, string(seeds), string(knobs), ts, ts)
	if err != nil {
		return st, err
	}
	st.ID, _ = res.LastInsertId()
	st.CreatedAt, st.UpdatedAt = ts, ts
	return st, nil
}

const stationCols = "id, user_id, name, seeds, knobs, created_at, updated_at"

func scanStation(sc interface{ Scan(...any) error }) (Station, error) {
	var st Station
	var seeds, knobs string
	if err := sc.Scan(&st.ID, &st.UserID, &st.Name, &seeds, &knobs, &st.CreatedAt, &st.UpdatedAt); err != nil {
		return st, err
	}
	st.Knobs = DefaultKnobs()
	_ = json.Unmarshal([]byte(seeds), &st.Seeds)
	_ = json.Unmarshal([]byte(knobs), &st.Knobs)
	return st, nil
}

// Station returns one of the user's stations.
func (s *Store) Station(ctx context.Context, userID, id int64) (Station, error) {
	st, err := scanStation(s.db.QueryRowContext(ctx,
		"SELECT "+stationCols+" FROM stations WHERE id = ? AND user_id = ?", id, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return st, ErrNotFound
	}
	return st, err
}

// Stations lists a user's stations, most recently changed first.
func (s *Store) Stations(ctx context.Context, userID int64) ([]Station, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+stationCols+" FROM stations WHERE user_id = ? ORDER BY updated_at DESC", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Station{}
	for rows.Next() {
		st, err := scanStation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// UpdateStation saves name, seeds and knobs.
func (s *Store) UpdateStation(ctx context.Context, st Station) (Station, error) {
	seeds, _ := json.Marshal(st.Seeds)
	knobs, _ := json.Marshal(st.Knobs)
	st.UpdatedAt = now()
	res, err := s.db.ExecContext(ctx,
		"UPDATE stations SET name = ?, seeds = ?, knobs = ?, updated_at = ? WHERE id = ? AND user_id = ?",
		st.Name, string(seeds), string(knobs), st.UpdatedAt, st.ID, st.UserID)
	if err != nil {
		return st, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return st, ErrNotFound
	}
	return st, nil
}

// TouchStation bumps updated_at (the station list is ordered by last use).
func (s *Store) TouchStation(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE stations SET updated_at = ? WHERE id = ?", now(), id)
	return err
}

// DeleteStation removes a station and its events. Its standing likes stay in the account (kept_likes).
func (s *Store) DeleteStation(ctx context.Context, userID, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM stations WHERE id = ? AND user_id = ?", id, userID).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if err := keepLikes(ctx, tx, userID, "station "+name, "FROM events WHERE station_id = ?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM stations WHERE id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// Event is one entry in a station's append-only log.
type Event struct {
	ID         int64    `json:"id"`
	StationID  int64    `json:"station_id"`
	PlaylistID int64    `json:"playlist_id,omitempty"` // a playlist's event (StationID 0), from playlist_events
	UserID     int64    `json:"user_id"`
	TrackID    string   `json:"track_id"`
	Type       string   `json:"type"`
	Pos        *float64 `json:"pos,omitempty"`
	Detail     string   `json:"detail,omitempty"`
	TS         string   `json:"ts"`
}

// AddEvents appends events in one transaction; TS is filled in when empty.
func (s *Store) AddEvents(ctx context.Context, evs []Event) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx,
		"INSERT INTO events(station_id, user_id, track_id, type, pos, detail, ts) VALUES (?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range evs {
		ts := e.TS
		if ts == "" {
			ts = now()
		}
		if _, err := stmt.ExecContext(ctx, e.StationID, e.UserID, e.TrackID, e.Type, e.Pos, e.Detail, ts); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Events returns a station's log in order. since filters by timestamp (RFC 3339; "" = all).
func (s *Store) Events(ctx context.Context, stationID int64, since string) ([]Event, error) {
	return s.events(ctx, `SELECT id, station_id, user_id, track_id, type, pos, detail, ts
		FROM events WHERE station_id = ? AND ts >= ? ORDER BY id`, stationID, since)
}

// StationHistory is what a station's state is built from: every event since the given time, plus the
// standing ones of any age (votes, bans, adjustments), so a like or a ban never expires with the history.
func (s *Store) StationHistory(ctx context.Context, stationID int64, since string) ([]Event, error) {
	return s.events(ctx, `SELECT id, station_id, user_id, track_id, type, pos, detail, ts
		FROM events WHERE station_id = ? AND (ts >= ? OR type IN ('up', 'love', 'down', 'unvote', 'ban_artist', 'unban_artist',
		'ban_song', 'unban_song', 'artist_adjust')) ORDER BY id`, stationID, since)
}

func (s *Store) events(ctx context.Context, query string, args ...any) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var pos sql.NullFloat64
		if err := rows.Scan(&e.ID, &e.StationID, &e.UserID, &e.TrackID, &e.Type, &pos, &e.Detail, &e.TS); err != nil {
			return nil, err
		}
		if pos.Valid {
			e.Pos = &pos.Float64
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
