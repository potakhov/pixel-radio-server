// Package store owns the SQLite database: schema, migrations and every query.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// ErrNotFound is returned when a row doesn't exist (or isn't visible to the caller).
var ErrNotFound = errors.New("not found")

// Store wraps the database handle.
type Store struct {
	db *sql.DB
}

// migrations run in order; each entry is applied once, tracked by PRAGMA user_version.
var migrations = []string{
	`CREATE TABLE tracks (
		track_id    TEXT PRIMARY KEY,         -- sha1 of the audio payload, tags excluded (analyzer)
		path        TEXT NOT NULL,            -- under the music folder (migration 11: was M:\…)
		artist      TEXT NOT NULL,
		album_path  TEXT NOT NULL DEFAULT '',
		album       TEXT NOT NULL DEFAULT '',
		year        TEXT NOT NULL DEFAULT '',
		kind        TEXT NOT NULL DEFAULT '',
		disc        TEXT NOT NULL DEFAULT '',
		track_no    TEXT NOT NULL DEFAULT '',
		title       TEXT NOT NULL DEFAULT '',
		genres      TEXT NOT NULL DEFAULT '',
		duration    REAL NOT NULL DEFAULT 0,
		lufs        REAL,
		peak        REAL,
		embedding   BLOB NOT NULL,            -- float16[1280]
		styles      BLOB NOT NULL,            -- float16[400]
		analyzer_version INTEGER NOT NULL,
		present     INTEGER NOT NULL DEFAULT 1,
		updated_at  TEXT NOT NULL
	);
	CREATE INDEX tracks_artist ON tracks(artist);
	CREATE TABLE meta (key TEXT PRIMARY KEY, value BLOB NOT NULL);
	CREATE TABLE users (
		id         INTEGER PRIMARY KEY,
		name       TEXT NOT NULL UNIQUE COLLATE NOCASE,
		pw_hash    TEXT NOT NULL,
		is_admin   INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL
	);
	CREATE TABLE sessions (
		token_hash TEXT PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		created_at TEXT NOT NULL,
		expires_at TEXT NOT NULL,
		user_agent TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE stations (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name       TEXT NOT NULL,
		seeds      TEXT NOT NULL,             -- JSON array of artist names
		knobs      TEXT NOT NULL,             -- JSON object
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE TABLE events (
		id         INTEGER PRIMARY KEY,
		station_id INTEGER NOT NULL REFERENCES stations(id) ON DELETE CASCADE,
		user_id    INTEGER NOT NULL,
		track_id   TEXT NOT NULL DEFAULT '',
		type       TEXT NOT NULL,             -- pick, play_start, play_end, skip, up, down, unvote, ban_artist, unban_artist
		pos        REAL,                      -- seconds into the track
		detail     TEXT NOT NULL DEFAULT '',  -- JSON (score breakdown for picks, artist for bans)
		ts         TEXT NOT NULL
	);
	CREATE INDEX events_station ON events(station_id, id);`,
	// 2: account-wide overrides, and fast per-user vote lookups for the account profile
	`CREATE TABLE account_overrides (
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		kind       TEXT NOT NULL,             -- ban_artist | ban_song | artist_adjust
		target     TEXT NOT NULL,             -- artist name, or a track ID standing for its song
		value      REAL NOT NULL DEFAULT 0,   -- artist_adjust: -1..1
		updated_at TEXT NOT NULL,
		PRIMARY KEY (user_id, kind, target)
	);
	CREATE INDEX events_user_type ON events(user_id, type);`,
	// 3: the weekly Telegram digest: who gets one, and what each account asked not to see again
	`ALTER TABLE users ADD COLUMN digest_telegram INTEGER NOT NULL DEFAULT 0;
	CREATE TABLE digest_hidden (
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		kind       TEXT NOT NULL,             -- artist | album
		target     TEXT NOT NULL,             -- artist name, or "Artist — Album"
		mbid       TEXT NOT NULL DEFAULT '',  -- MusicBrainz artist or release-group ID, when known
		hidden_at  TEXT NOT NULL,
		PRIMARY KEY (user_id, kind, target)
	);
	CREATE INDEX events_user_ts ON events(user_id, ts);`,
	// device sessions (apps): a name the client gave at login, and when the session was last used
	`ALTER TABLE sessions ADD COLUMN device TEXT NOT NULL DEFAULT '';
	ALTER TABLE sessions ADD COLUMN last_seen TEXT NOT NULL DEFAULT '';
	UPDATE sessions SET last_seen = created_at;
	CREATE INDEX sessions_user ON sessions(user_id);`,
	// 5: playlists. An item is a track, or an artist kept up to date ("live"); a live entry's songs
	// can be hidden one by one. Playlist events are their own log: stations never see them, the account profile does.
	`CREATE TABLE playlists (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name       TEXT NOT NULL,
		shuffle    INTEGER NOT NULL DEFAULT 0,
		cursor     TEXT NOT NULL DEFAULT '',  -- JSON: where playback is, for resuming on another device
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE INDEX playlists_user ON playlists(user_id);
	CREATE TABLE playlist_items (
		id          INTEGER PRIMARY KEY,
		playlist_id INTEGER NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
		position    INTEGER NOT NULL,         -- sparse (steps of 1024), so a move rewrites one row
		kind        TEXT NOT NULL,            -- track | artist
		ref         TEXT NOT NULL,            -- track ID, or artist name
		artist      TEXT NOT NULL DEFAULT '', -- track rows: what the track was, to find it again if its ID goes
		title       TEXT NOT NULL DEFAULT '',
		album       TEXT NOT NULL DEFAULT '',
		duration    REAL NOT NULL DEFAULT 0,
		added_at    TEXT NOT NULL
	);
	CREATE INDEX playlist_items_pl ON playlist_items(playlist_id, position);
	CREATE TABLE playlist_hidden (
		item_id  INTEGER NOT NULL REFERENCES playlist_items(id) ON DELETE CASCADE,
		track_id TEXT NOT NULL,
		PRIMARY KEY (item_id, track_id)
	);
	CREATE TABLE playlist_events (
		id          INTEGER PRIMARY KEY,
		playlist_id INTEGER NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
		user_id     INTEGER NOT NULL,
		track_id    TEXT NOT NULL DEFAULT '',
		type        TEXT NOT NULL,            -- play_start, play_end, skip, up, love, unvote
		pos         REAL,
		ts          TEXT NOT NULL
	);
	CREATE INDEX playlist_events_pl ON playlist_events(playlist_id, id);
	CREATE INDEX playlist_events_user_type ON playlist_events(user_id, type);`,
	// 6: likes outlive their station or playlist (the owner's call, 2026-11-09): deleting one keeps its standing
	// 👍 and 👍👍 here, still part of the account profile
	`CREATE TABLE kept_likes (
		user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		track_id TEXT NOT NULL,
		type     TEXT NOT NULL,             -- up | love
		source   TEXT NOT NULL,             -- where it was given: "station Doom and Gloom", "playlist Winter drive"
		ts       TEXT NOT NULL,
		PRIMARY KEY (user_id, track_id, source)
	);`,
	// 7: the queue: on-demand play is a hidden playlist, one per account
	`ALTER TABLE playlists ADD COLUMN kind TEXT NOT NULL DEFAULT '';  -- '' a playlist, 'queue' the queue
	CREATE UNIQUE INDEX playlists_queue ON playlists(user_id) WHERE kind = 'queue';`,
	// 8: the weekly Telegram digest is gone (2026-12-12). What an account hid from it stays hidden among the
	// suggested artists on the Account page; hidden albums go with the digest.
	`ALTER TABLE digest_hidden RENAME TO hidden_suggestions;
	DELETE FROM hidden_suggestions WHERE kind <> 'artist';
	ALTER TABLE users DROP COLUMN digest_telegram;`,
	// 9: what the analyzer did (GET /api/activity): runs, failures and recoveries, newest kept
	`CREATE TABLE activity (
		id   INTEGER PRIMARY KEY AUTOINCREMENT,
		at   TEXT NOT NULL,
		kind TEXT NOT NULL,   -- analysis_started | analysis_done | analysis_failed | ... (analyzer/watch.py)
		data TEXT NOT NULL    -- a JSON object
	);`,
	// 10: when each account last signed in, for the admins' Family accounts list. Before this it is the newest
	// session still kept (a signed-out one is gone), "" when there is none.
	`ALTER TABLE users ADD COLUMN last_login_at TEXT NOT NULL DEFAULT '';
	UPDATE users SET last_login_at = COALESCE((SELECT MAX(created_at) FROM sessions WHERE user_id = users.id), '');`,
	// 11: the built-in scanner. Paths are relative to the music folder with forward slashes (they were the Windows
	// catalog's M:\Artist\Album\file); tracks remember their file's size and time (the catalog page) and their album
	// as the library pages group it (the first two folders, as before, until the analyzer sends its own).
	`ALTER TABLE tracks ADD COLUMN album_folder TEXT NOT NULL DEFAULT '';
	ALTER TABLE tracks ADD COLUMN size INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tracks ADD COLUMN mtime TEXT NOT NULL DEFAULT '';
	UPDATE tracks SET
		path = trim(replace(CASE WHEN path GLOB '[A-Za-z]:[\\/]*' THEN substr(path, 4) ELSE path END, '\', '/'), '/'),
		album_path = trim(replace(album_path, '\', '/'), '/');
	UPDATE tracks SET album_folder = CASE WHEN instr(album_path, '/') = 0 THEN album_path
		WHEN instr(substr(album_path, instr(album_path, '/') + 1), '/') = 0 THEN album_path
		ELSE substr(album_path, 1, instr(album_path, '/') + instr(substr(album_path, instr(album_path, '/') + 1), '/') - 1) END;`,
}

// Open opens (creating if needed) the database at path and applies migrations.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.ToSlash(path) +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One writer at a time is SQLite's model anyway; a single connection also keeps the
	// pragmas above applied to every statement.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	var v int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Snapshot writes a consistent copy of the database to dest (VACUUM INTO).
func (s *Store) Snapshot(ctx context.Context, dest string) error {
	tmp := dest + ".tmp"
	_ = os.Remove(tmp)
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// ---------------------------------------------------------------- meta

// GetMeta returns a meta value, or ErrNotFound.
func (s *Store) GetMeta(ctx context.Context, key string) ([]byte, error) {
	var v []byte
	err := s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

// SetMeta stores a meta value.
func (s *Store) SetMeta(ctx context.Context, key string, value []byte) error {
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}
