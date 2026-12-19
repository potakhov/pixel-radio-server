package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Playlist is one person's fixed list.
type Playlist struct {
	ID        int64          `json:"id"`
	UserID    int64          `json:"user_id"`
	Name      string         `json:"name"`
	Shuffle   bool           `json:"shuffle"`
	Kind      string         `json:"kind,omitempty"` // "queue" for the queue
	Cursor    PlaylistCursor `json:"cursor"`
	CreatedAt string         `json:"created_at"`
	UpdatedAt string         `json:"updated_at"`
}

// PlaylistCursor is where a playlist's playback is, so another device carries on from there.
type PlaylistCursor struct {
	TrackID string  `json:"track_id,omitempty"`
	Pos     float64 `json:"pos,omitempty"`  // seconds into the track
	Seed    int64   `json:"seed,omitempty"` // the shuffle permutation's seed
	At      int     `json:"at,omitempty"`   // the place in the shuffled cycle (or in the list, unshuffled)
}

// PlaylistItem is one row: a track, or an artist whose songs the playlist follows.
type PlaylistItem struct {
	ID       int64   `json:"id"`
	Position int64   `json:"-"`
	Kind     string  `json:"kind"` // track | artist
	Ref      string  `json:"ref"`  // track ID, or artist name
	Artist   string  `json:"-"`    // track rows: what the track was, to find it again if its ID goes
	Title    string  `json:"-"`
	Album    string  `json:"-"`
	Duration float64 `json:"-"`
	AddedAt  string  `json:"added_at"`
}

// PositionStep spaces item positions, so a move usually rewrites just the moved row.
const PositionStep = 1024

// CreatePlaylist adds an empty playlist.
func (s *Store) CreatePlaylist(ctx context.Context, userID int64, name string) (Playlist, error) {
	ts := now()
	res, err := s.db.ExecContext(ctx, "INSERT INTO playlists(user_id, name, created_at, updated_at) VALUES (?,?,?,?)",
		userID, name, ts, ts)
	if err != nil {
		return Playlist{}, err
	}
	id, _ := res.LastInsertId()
	return Playlist{ID: id, UserID: userID, Name: name, CreatedAt: ts, UpdatedAt: ts}, nil
}

const playlistCols = "id, user_id, name, shuffle, kind, cursor, created_at, updated_at"

func scanPlaylist(sc interface{ Scan(...any) error }) (Playlist, error) {
	var p Playlist
	var cursor string
	if err := sc.Scan(&p.ID, &p.UserID, &p.Name, &p.Shuffle, &p.Kind, &cursor, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return p, err
	}
	_ = json.Unmarshal([]byte(cursor), &p.Cursor)
	return p, nil
}

// Playlist returns one of the user's playlists.
func (s *Store) Playlist(ctx context.Context, userID, id int64) (Playlist, error) {
	p, err := scanPlaylist(s.db.QueryRowContext(ctx,
		"SELECT "+playlistCols+" FROM playlists WHERE id = ? AND user_id = ?", id, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// Playlists lists a user's playlists, most recently used first (not the queue).
func (s *Store) Playlists(ctx context.Context, userID int64) ([]Playlist, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+playlistCols+" FROM playlists WHERE user_id = ? AND kind = '' ORDER BY updated_at DESC", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Playlist{}
	for rows.Next() {
		p, err := scanPlaylist(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// QueueName is the queue's name while it is empty.
const QueueName = "Queue"

// Queue returns the user's queue, made on first use.
func (s *Store) Queue(ctx context.Context, userID int64) (Playlist, error) {
	q := "SELECT " + playlistCols + " FROM playlists WHERE user_id = ? AND kind = 'queue'"
	p, err := scanPlaylist(s.db.QueryRowContext(ctx, q, userID))
	if !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	ts := now()
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO playlists(user_id, name, kind, created_at, updated_at)
		VALUES (?, ?, 'queue', ?, ?)`, userID, QueueName, ts, ts); err != nil {
		return p, err
	}
	return scanPlaylist(s.db.QueryRowContext(ctx, q, userID))
}

// SetPlaylist replaces a playlist's rows, name, shuffle switch and cursor at once: the queue, when something new
// plays in it.
func (s *Store) SetPlaylist(ctx context.Context, p Playlist, items []PlaylistItem) ([]PlaylistItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	b, _ := json.Marshal(p.Cursor)
	res, err := tx.ExecContext(ctx, "UPDATE playlists SET name = ?, shuffle = ?, cursor = ?, updated_at = ? WHERE id = ? AND user_id = ?",
		p.Name, p.Shuffle, string(b), now(), p.ID, p.UserID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM playlist_items WHERE playlist_id = ?", p.ID); err != nil {
		return nil, err
	}
	out, err := insertItems(ctx, tx, p.ID, items, 0, PositionStep)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// UpdatePlaylist saves the name and the shuffle switch.
func (s *Store) UpdatePlaylist(ctx context.Context, p Playlist) error {
	return s.changed(s.db.ExecContext(ctx, "UPDATE playlists SET name = ?, shuffle = ?, updated_at = ? WHERE id = ? AND user_id = ?",
		p.Name, p.Shuffle, now(), p.ID, p.UserID))
}

// SetPlaylistCursor records where playback is (and marks the playlist used).
func (s *Store) SetPlaylistCursor(ctx context.Context, userID, id int64, c PlaylistCursor) error {
	b, _ := json.Marshal(c)
	return s.changed(s.db.ExecContext(ctx, "UPDATE playlists SET cursor = ?, updated_at = ? WHERE id = ? AND user_id = ?",
		string(b), now(), id, userID))
}

// DeletePlaylist removes a playlist, its items and its events. Its standing likes stay in the account (kept_likes).
func (s *Store) DeletePlaylist(ctx context.Context, userID, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM playlists WHERE id = ? AND user_id = ?", id, userID).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if err := keepLikes(ctx, tx, userID, "playlist "+name, "FROM playlist_events WHERE playlist_id = ?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM playlists WHERE id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// changed turns "no row matched" into ErrNotFound.
func (s *Store) changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PlaylistItems returns a playlist's rows in order.
func (s *Store) PlaylistItems(ctx context.Context, playlistID int64) ([]PlaylistItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, position, kind, ref, artist, title, album, duration, added_at
		FROM playlist_items WHERE playlist_id = ? ORDER BY position, id`, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlaylistItem{}
	for rows.Next() {
		var it PlaylistItem
		if err := rows.Scan(&it.ID, &it.Position, &it.Kind, &it.Ref, &it.Artist, &it.Title, &it.Album, &it.Duration, &it.AddedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// AddPlaylistItems appends rows at the end, in order, and returns them with their IDs.
func (s *Store) AddPlaylistItems(ctx context.Context, playlistID int64, items []PlaylistItem) ([]PlaylistItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var last int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(position), 0) FROM playlist_items WHERE playlist_id = ?",
		playlistID).Scan(&last); err != nil {
		return nil, err
	}
	out, err := insertItems(ctx, tx, playlistID, items, last, PositionStep)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE playlists SET updated_at = ? WHERE id = ?", now(), playlistID); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

func insertItems(ctx context.Context, tx *sql.Tx, playlistID int64, items []PlaylistItem, after, step int64) ([]PlaylistItem, error) {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO playlist_items(playlist_id, position, kind, ref, artist, title, album,
		duration, added_at) VALUES (?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	ts := now()
	out := make([]PlaylistItem, len(items))
	for k, it := range items {
		it.Position = after + int64(k+1)*step
		if it.AddedAt == "" {
			it.AddedAt = ts
		}
		res, err := stmt.ExecContext(ctx, playlistID, it.Position, it.Kind, it.Ref, it.Artist, it.Title, it.Album, it.Duration, it.AddedAt)
		if err != nil {
			return nil, err
		}
		it.ID, _ = res.LastInsertId()
		out[k] = it
	}
	return out, nil
}

// InsertPlaylistItems puts rows right after another row (after = 0: first), in order, and returns them with
// their IDs.
func (s *Store) InsertPlaylistItems(ctx context.Context, playlistID, after int64, items []PlaylistItem) ([]PlaylistItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := itemPositions(ctx, tx, playlistID)
	if err != nil {
		return nil, err
	}
	k := -1 // the row they go after
	if after != 0 {
		for i, r := range rows {
			if r[0] == after {
				k = i
			}
		}
		if k < 0 {
			return nil, ErrNotFound
		}
	}
	n := int64(len(items))
	lo := int64(0)
	if k >= 0 {
		lo = rows[k][1]
	}
	hi := lo + (n+1)*PositionStep
	if k+1 < len(rows) {
		hi = rows[k+1][1]
	}
	if hi-lo <= n {
		// no room before the next row: push everything after it down
		shift := (n + 1) * PositionStep
		if _, err := tx.ExecContext(ctx, "UPDATE playlist_items SET position = position + ? WHERE playlist_id = ? AND position > ?",
			shift, playlistID, lo); err != nil {
			return nil, err
		}
		hi += shift
	}
	out, err := insertItems(ctx, tx, playlistID, items, lo, (hi-lo)/(n+1))
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE playlists SET updated_at = ? WHERE id = ?", now(), playlistID); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// DeletePlaylistItem removes one row (a live artist entry with it).
func (s *Store) DeletePlaylistItem(ctx context.Context, playlistID, itemID int64) error {
	return s.changed(s.db.ExecContext(ctx, "DELETE FROM playlist_items WHERE id = ? AND playlist_id = ?", itemID, playlistID))
}

// MovePlaylistItem puts a row right after another (after = 0: first).
func (s *Store) MovePlaylistItem(ctx context.Context, playlistID, itemID, after int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	items, err := itemPositions(ctx, tx, playlistID)
	if err != nil {
		return err
	}
	// the order without the moved row, then where it goes
	var order []int64
	found, at := false, -1
	for _, it := range items {
		if it[0] == itemID {
			found = true
			continue
		}
		order = append(order, it[0])
		if it[0] == after {
			at = len(order)
		}
	}
	if !found || (after != 0 && at < 0) {
		return ErrNotFound
	}
	if after == 0 {
		at = 0
	}
	pos := map[int64]int64{}
	for _, it := range items {
		pos[it[0]] = it[1]
	}
	lo := int64(0)
	if at > 0 {
		lo = pos[order[at-1]]
	}
	hi := lo + 2*PositionStep
	if at < len(order) {
		hi = pos[order[at]]
	}
	if hi-lo >= 2 {
		_, err = tx.ExecContext(ctx, "UPDATE playlist_items SET position = ? WHERE id = ?", lo+(hi-lo)/2, itemID)
	} else {
		// no room between the neighbours: renumber the whole list
		order = append(order[:at], append([]int64{itemID}, order[at:]...)...)
		for k, id := range order {
			if _, err = tx.ExecContext(ctx, "UPDATE playlist_items SET position = ? WHERE id = ?", int64(k+1)*PositionStep, id); err != nil {
				break
			}
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func itemPositions(ctx context.Context, tx *sql.Tx, playlistID int64) ([][2]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, position FROM playlist_items WHERE playlist_id = ? ORDER BY position, id", playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]int64
	for rows.Next() {
		var r [2]int64
		if err := rows.Scan(&r[0], &r[1]); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReplacePlaylistItem puts rows where one row was, in order, and removes it: freezing a live artist entry into
// its songs. The row's hidden songs go with it.
func (s *Store) ReplacePlaylistItem(ctx context.Context, playlistID, itemID int64, items []PlaylistItem) ([]PlaylistItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := itemPositions(ctx, tx, playlistID)
	if err != nil {
		return nil, err
	}
	k := -1
	for i, r := range rows {
		if r[0] == itemID {
			k = i
		}
	}
	if k < 0 {
		return nil, ErrNotFound
	}
	lo, hi := rows[k][1], rows[k][1]+int64(len(items)+1)*PositionStep
	if k+1 < len(rows) {
		hi = rows[k+1][1]
	}
	if hi-lo <= int64(len(items)) {
		// not enough room before the next row: push everything after this one down
		shift := int64(len(items)+1) * PositionStep
		if _, err := tx.ExecContext(ctx, "UPDATE playlist_items SET position = position + ? WHERE playlist_id = ? AND position > ?",
			shift, playlistID, lo); err != nil {
			return nil, err
		}
		hi += shift
	}
	step := (hi - lo) / int64(len(items)+1)
	out, err := insertItems(ctx, tx, playlistID, items, lo, step)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM playlist_items WHERE id = ?", itemID); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// RepointPlaylistItem rewrites a track row to another track (its own was replaced by a better release).
func (s *Store) RepointPlaylistItem(ctx context.Context, itemID int64, it PlaylistItem) error {
	_, err := s.db.ExecContext(ctx, "UPDATE playlist_items SET ref = ?, artist = ?, title = ?, album = ?, duration = ? WHERE id = ?",
		it.Ref, it.Artist, it.Title, it.Album, it.Duration, itemID)
	return err
}

// PlaylistHidden returns, per live artist row, the tracks hidden from it.
func (s *Store) PlaylistHidden(ctx context.Context, playlistID int64) (map[int64][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT h.item_id, h.track_id FROM playlist_hidden h
		JOIN playlist_items i ON i.id = h.item_id WHERE i.playlist_id = ?`, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var tr string
		if err := rows.Scan(&id, &tr); err != nil {
			return nil, err
		}
		out[id] = append(out[id], tr)
	}
	return out, rows.Err()
}

// HidePlaylistTrack hides one song from a live artist row.
func (s *Store) HidePlaylistTrack(ctx context.Context, itemID int64, trackID string) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO playlist_hidden(item_id, track_id) VALUES (?, ?)", itemID, trackID)
	return err
}

// AddPlaylistEvents appends to a playlist's log; TS is filled in when empty.
func (s *Store) AddPlaylistEvents(ctx context.Context, evs []Event) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx,
		"INSERT INTO playlist_events(playlist_id, user_id, track_id, type, pos, ts) VALUES (?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range evs {
		ts := e.TS
		if ts == "" {
			ts = now()
		}
		if _, err := stmt.ExecContext(ctx, e.PlaylistID, e.UserID, e.TrackID, e.Type, e.Pos, ts); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PlaylistVotes returns each track's standing vote in a playlist (up or love; an unvote clears it).
func (s *Store) PlaylistVotes(ctx context.Context, playlistID int64) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT track_id, type FROM playlist_events
		WHERE playlist_id = ? AND type IN ('up', 'love', 'unvote') ORDER BY id`, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var tr, typ string
		if err := rows.Scan(&tr, &typ); err != nil {
			return nil, err
		}
		if typ == "unvote" {
			delete(out, tr)
		} else {
			out[tr] = typ
		}
	}
	return out, rows.Err()
}
