package store

import (
	"context"
	"database/sql"
	"strings"
)

// Hidden is an artist an account said "not interested" to among its suggested artists (the Account page).
type Hidden struct {
	Name     string `json:"name"`
	MBID     string `json:"mbid,omitempty"`
	HiddenAt string `json:"hidden_at"`
}

// HideSuggestion records that the user doesn't want the artist suggested again (idempotent).
func (s *Store) HideSuggestion(ctx context.Context, userID int64, h Hidden) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO hidden_suggestions(user_id, kind, target, mbid, hidden_at) VALUES (?,'artist',?,?,?)
		ON CONFLICT(user_id, kind, target) DO UPDATE SET mbid = excluded.mbid`,
		userID, strings.TrimSpace(h.Name), h.MBID, now())
	return err
}

// UnhideSuggestion lets the artist be suggested again.
func (s *Store) UnhideSuggestion(ctx context.Context, userID int64, name string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM hidden_suggestions WHERE user_id = ? AND kind = 'artist' AND target = ?", userID, name)
	return err
}

// HiddenSuggestions lists the artists the user hid, newest first.
func (s *Store) HiddenSuggestions(ctx context.Context, userID int64) ([]Hidden, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT target, mbid, hidden_at FROM hidden_suggestions
		WHERE user_id = ? AND kind = 'artist' ORDER BY hidden_at DESC, target`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Hidden{}
	for rows.Next() {
		var h Hidden
		if err := rows.Scan(&h.Name, &h.MBID, &h.HiddenAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// UserEvents returns the user's station events (every station) at or after since (RFC 3339), oldest first.
func (s *Store) UserEvents(ctx context.Context, userID int64, since string) ([]Event, error) {
	return s.userEvents(ctx, `SELECT id, station_id, 0, user_id, track_id, type, pos, detail, ts FROM events
		WHERE user_id = ? AND ts >= ? ORDER BY id`, userID, since)
}

// UserPlaylistEvents returns the user's playlist events (the queue's included) at or after since, oldest first.
// They have StationID 0 and their PlaylistID set.
func (s *Store) UserPlaylistEvents(ctx context.Context, userID int64, since string) ([]Event, error) {
	return s.userEvents(ctx, `SELECT id, 0, playlist_id, user_id, track_id, type, pos, '', ts FROM playlist_events
		WHERE user_id = ? AND ts >= ? ORDER BY id`, userID, since)
}

func (s *Store) userEvents(ctx context.Context, q string, args ...any) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var pos sql.NullFloat64
		if err := rows.Scan(&e.ID, &e.StationID, &e.PlaylistID, &e.UserID, &e.TrackID, &e.Type, &pos, &e.Detail, &e.TS); err != nil {
			return nil, err
		}
		if pos.Valid {
			e.Pos = &pos.Float64
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
