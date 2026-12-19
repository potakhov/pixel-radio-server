package store

import (
	"context"
	"database/sql"
)

// Override is one account-wide setting.
type Override struct {
	Kind      string  `json:"kind"`   // ban_artist | ban_song | artist_adjust
	Target    string  `json:"target"` // artist name, or a track ID standing for its song
	Value     float64 `json:"value"`
	UpdatedAt string  `json:"updated_at"`
}

// OverrideKinds are the valid Override.Kind values.
var OverrideKinds = map[string]bool{"ban_artist": true, "ban_song": true, "artist_adjust": true}

// Overrides lists a user's account-wide overrides.
func (s *Store) Overrides(ctx context.Context, userID int64) ([]Override, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT kind, target, value, updated_at FROM account_overrides WHERE user_id = ? ORDER BY kind, target", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Override{}
	for rows.Next() {
		var o Override
		if err := rows.Scan(&o.Kind, &o.Target, &o.Value, &o.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SetOverride inserts or replaces one override.
func (s *Store) SetOverride(ctx context.Context, userID int64, o Override) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO account_overrides(user_id, kind, target, value, updated_at)
		VALUES (?,?,?,?,?) ON CONFLICT(user_id, kind, target) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		userID, o.Kind, o.Target, o.Value, now())
	return err
}

// DeleteOverride removes one override.
func (s *Store) DeleteOverride(ctx context.Context, userID int64, kind, target string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM account_overrides WHERE user_id = ? AND kind = ? AND target = ?",
		userID, kind, target)
	return err
}

// UserVoteEvents returns every vote event (up, love, down, unvote) across a user's stations and playlists, in time
// order. A playlist's events have StationID 0 and their PlaylistID set; a kept like (its station or playlist was
// deleted) has both 0.
func (s *Store) UserVoteEvents(ctx context.Context, userID int64) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.station_id, 0, e.user_id, e.track_id, e.type, e.ts
		FROM events e JOIN stations st ON st.id = e.station_id
		WHERE e.user_id = ? AND e.type IN ('up', 'love', 'down', 'unvote')
		UNION ALL
		SELECT id, 0, playlist_id, user_id, track_id, type, ts FROM playlist_events
		WHERE user_id = ? AND type IN ('up', 'love', 'unvote')
		UNION ALL
		SELECT 0, 0, 0, user_id, track_id, type, ts FROM kept_likes WHERE user_id = ?
		ORDER BY 7, 1`, userID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.StationID, &e.PlaylistID, &e.UserID, &e.TrackID, &e.Type, &e.TS); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// keepLikes copies the standing 👍 and 👍👍 of one station's or playlist's log (the latest vote per track, inside a
// transaction about to delete it) into kept_likes. from selects the log: a FROM … WHERE clause with one parameter.
func keepLikes(ctx context.Context, tx *sql.Tx, userID int64, source, from string, id int64) error {
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO kept_likes(user_id, track_id, type, source, ts)
		SELECT ?, track_id, type, ?, ts FROM (
			SELECT track_id, type, ts, ROW_NUMBER() OVER (PARTITION BY track_id ORDER BY id DESC) AS n
			`+from+` AND type IN ('up', 'love', 'unvote')
		) WHERE n = 1 AND type IN ('up', 'love')`, userID, source, id)
	return err
}

// DeleteKeptLike drops a kept like of a track (every source), when the account page's "Remove like" asks.
func (s *Store) DeleteKeptLike(ctx context.Context, userID int64, trackID string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM kept_likes WHERE user_id = ? AND track_id = ?", userID, trackID)
	return err
}

// StationStats counts a user's plays, skips and votes per station.
type StationStats struct {
	StationID int64 `json:"station_id"`
	Plays     int   `json:"plays"`
	Skips     int   `json:"skips"`
	Ups       int   `json:"ups"`
	Downs     int   `json:"downs"`
}

// UserStationStats returns StationStats for each of a user's stations.
func (s *Store) UserStationStats(ctx context.Context, userID int64) (map[int64]StationStats, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT station_id,
		SUM(type = 'play_start'), SUM(type = 'skip'), SUM(type IN ('up', 'love')), SUM(type = 'down')
		FROM events WHERE user_id = ? GROUP BY station_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]StationStats{}
	for rows.Next() {
		var st StationStats
		if err := rows.Scan(&st.StationID, &st.Plays, &st.Skips, &st.Ups, &st.Downs); err != nil {
			return nil, err
		}
		out[st.StationID] = st
	}
	return out, rows.Err()
}
