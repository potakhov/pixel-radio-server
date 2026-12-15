package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// User is a family member's account.
type User struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	IsAdmin bool   `json:"is_admin"`
	PWHash  string `json:"-"`
}

// CreateUser adds a user. The name is unique, case-insensitively.
func (s *Store) CreateUser(ctx context.Context, name, pwHash string, admin bool) (int64, error) {
	res, err := s.db.ExecContext(ctx, "INSERT INTO users(name, pw_hash, is_admin, created_at) VALUES (?,?,?,?)",
		name, pwHash, admin, now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// SetPassword replaces a user's password hash and signs them out everywhere.
func (s *Store) SetPassword(ctx context.Context, name, pwHash string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE users SET pw_hash = ? WHERE name = ?", pwHash, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, err = s.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE name = ?)", name)
	return err
}

// UserByName looks a user up by name (case-insensitive).
func (s *Store) UserByName(ctx context.Context, name string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, "SELECT id, name, is_admin, pw_hash FROM users WHERE name = ?", name).
		Scan(&u.ID, &u.Name, &u.IsAdmin, &u.PWHash)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// Users lists all users.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, is_admin FROM users ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Name, &u.IsAdmin); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CreateSession stores a session by the hash of its token. device is the name an app gave at login ("" for
// a browser).
func (s *Store) CreateSession(ctx context.Context, tokenHash string, userID int64, ttl time.Duration, ua, device string) error {
	t := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO sessions(token_hash, user_id, created_at, expires_at, user_agent, device, last_seen) VALUES (?,?,?,?,?,?,?)",
		tokenHash, userID, t, time.Now().UTC().Add(ttl).Format(time.RFC3339Nano), ua, device, t)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE users SET last_login_at = ? WHERE id = ?", t, userID)
	return err
}

// Session is one signed-in browser or device, for the account page.
type Session struct {
	ID        string `json:"id"` // the first 16 hex digits of the token hash
	Device    string `json:"device"`
	UserAgent string `json:"user_agent"`
	CreatedAt string `json:"created_at"`
	LastSeen  string `json:"last_seen"` // to the day: it is written when the expiry slides
	Current   bool   `json:"current"`
}

// SessionIDLen is the length of a Session.ID.
const SessionIDLen = 16

// Sessions lists a user's live sessions, most recently used first; current marks the caller's.
func (s *Store) Sessions(ctx context.Context, userID int64, current string) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT token_hash, device, user_agent, created_at, last_seen FROM sessions
		WHERE user_id = ? AND expires_at > ? ORDER BY last_seen DESC`, userID, now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var hash string
		var x Session
		if err := rows.Scan(&hash, &x.Device, &x.UserAgent, &x.CreatedAt, &x.LastSeen); err != nil {
			return nil, err
		}
		x.ID, x.Current = hash[:SessionIDLen], hash == current
		out = append(out, x)
	}
	return out, rows.Err()
}

// DeleteUserSession signs out one of a user's sessions by its Session.ID.
func (s *Store) DeleteUserSession(ctx context.Context, userID int64, id string) error {
	if len(id) != SessionIDLen {
		return ErrNotFound
	}
	res, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND substr(token_hash, 1, ?) = ?",
		userID, SessionIDLen, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SessionUser resolves a session token hash to its user and slides the expiry forward.
func (s *Store) SessionUser(ctx context.Context, tokenHash string, ttl time.Duration) (User, error) {
	var u User
	var exp string
	err := s.db.QueryRowContext(ctx, `SELECT u.id, u.name, u.is_admin, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?`, tokenHash).
		Scan(&u.ID, &u.Name, &u.IsAdmin, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	expires, _ := time.Parse(time.RFC3339Nano, exp)
	now := time.Now().UTC()
	if now.After(expires) {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
		return u, ErrNotFound
	}
	// Slide only when more than a day has passed, so every request isn't a write.
	if expires.Sub(now) < ttl-24*time.Hour {
		_, _ = s.db.ExecContext(ctx, "UPDATE sessions SET expires_at = ?, last_seen = ? WHERE token_hash = ?",
			now.Add(ttl).Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), tokenHash)
	}
	return u, nil
}

// DeleteSession signs a session out.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
	return err
}

// UserRow is a user with summary data for the admin page.
type UserRow struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	IsAdmin      bool      `json:"is_admin"`
	CreatedAt    string    `json:"created_at"`
	Stations     int       `json:"stations"`
	LastLogin    string    `json:"last_login"`    // the last sign-in; "" for none
	LastListened string    `json:"last_listened"` // the last track started anywhere; "" for none
	Week         Listening `json:"week"`          // the last 7 days
	Month        Listening `json:"month"`         // the last 30 days
}

// Listening is an account's listening over a period, on stations, playlists and the queue, counted as the Account
// page counts it: tracks started, and seconds listened (where each track ended or was skipped).
type Listening struct {
	Plays   int     `json:"plays"`
	Seconds float64 `json:"seconds"`
}

// UserRows lists all users with their station counts, last sign-in and listening as of now.
func (s *Store) UserRows(ctx context.Context, now time.Time) ([]UserRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.id, u.name, u.is_admin, u.created_at, u.last_login_at,
		(SELECT COUNT(*) FROM stations st WHERE st.user_id = u.id) FROM users u ORDER BY u.name`)
	if err != nil {
		return nil, err
	}
	out := []UserRow{}
	byID := map[int64]int{}
	for rows.Next() {
		var u UserRow
		if err := rows.Scan(&u.ID, &u.Name, &u.IsAdmin, &u.CreatedAt, &u.LastLogin, &u.Stations); err != nil {
			rows.Close()
			return nil, err
		}
		byID[u.ID] = len(out)
		out = append(out, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	week := now.AddDate(0, 0, -7).UTC().Format(time.RFC3339Nano)
	month := now.AddDate(0, 0, -30).UTC().Format(time.RFC3339Nano)
	// both event logs: stations, and playlists with the queue
	rows, err = s.db.QueryContext(ctx, `SELECT user_id,
		SUM(type = 'play_start' AND ts >= ?1),
		SUM(CASE WHEN type IN ('play_end', 'skip') AND pos > 0 AND ts >= ?1 THEN pos ELSE 0 END),
		SUM(type = 'play_start' AND ts >= ?2),
		SUM(CASE WHEN type IN ('play_end', 'skip') AND pos > 0 AND ts >= ?2 THEN pos ELSE 0 END),
		COALESCE(MAX(CASE WHEN type = 'play_start' THEN ts END), '')
		FROM (SELECT user_id, type, pos, ts FROM events WHERE type IN ('play_start', 'play_end', 'skip')
			UNION ALL SELECT user_id, type, pos, ts FROM playlist_events WHERE type IN ('play_start', 'play_end', 'skip'))
		GROUP BY user_id`, week, month)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var w, m Listening
		var last string
		if err := rows.Scan(&id, &w.Plays, &w.Seconds, &m.Plays, &m.Seconds, &last); err != nil {
			return nil, err
		}
		if k, ok := byID[id]; ok {
			out[k].Week, out[k].Month, out[k].LastListened = w, m, last
		}
	}
	return out, rows.Err()
}

// UserByID looks a user up by ID.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, "SELECT id, name, is_admin, pw_hash FROM users WHERE id = ?", id).
		Scan(&u.ID, &u.Name, &u.IsAdmin, &u.PWHash)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// SetPasswordByID replaces a user's password hash and ends their sessions, except the one whose
// token hash is keep (so changing your own password doesn't sign you out of this browser).
func (s *Store) SetPasswordByID(ctx context.Context, id int64, pwHash, keep string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE users SET pw_hash = ? WHERE id = ?", pwHash, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, err = s.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?", id, keep)
	return err
}

// SetAdmin grants or revokes admin.
func (s *Store) SetAdmin(ctx context.Context, id int64, admin bool) error {
	res, err := s.db.ExecContext(ctx, "UPDATE users SET is_admin = ? WHERE id = ?", admin, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountAdmins counts admin accounts.
func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE is_admin = 1").Scan(&n)
	return n, err
}

// DeleteUser removes a user; their sessions, stations, events and overrides go with them (cascade).
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrHasUsers: the first account already exists.
var ErrHasUsers = errors.New("store: there are accounts already")

// HasUsers reports whether any account exists.
func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users)").Scan(&n)
	return n == 1, err
}

// CreateFirstUser adds an admin, only while there is no account at all (two browsers racing through first-run
// setup can't both win).
func (s *Store) CreateFirstUser(ctx context.Context, name, pwHash string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO users(name, pw_hash, is_admin, created_at)
		SELECT ?, ?, 1, ? WHERE NOT EXISTS (SELECT 1 FROM users)`, name, pwHash, now())
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrHasUsers
	}
	return res.LastInsertId()
}
