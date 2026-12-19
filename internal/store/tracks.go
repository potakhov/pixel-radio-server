package store

import (
	"context"
	"database/sql"
	"strings"
)

// Track is one analyzed audio file.
type Track struct {
	TrackID string `json:"track_id"`
	// Path is the file's path under the music folder, with forward slashes: Artist/2005 Album/01 - Title.mp3.
	Path      string `json:"path"`
	Artist    string `json:"artist"`
	AlbumPath string `json:"album_path"` // the folder the file is in, minus a disc folder (CD 1)
	// AlbumFolder is the album as the library pages show it: usually AlbumPath; for the folder layout
	// (Artist/YYYY Album/…) the first two folders, so an edition nested in its album's folder is the same album.
	AlbumFolder     string   `json:"album_folder"`
	Size            int64    `json:"size"`  // bytes
	Mtime           string   `json:"mtime"` // the file's modification time, RFC 3339 (UTC)
	Album           string   `json:"album"`
	Year            string   `json:"year"`
	Kind            string   `json:"kind"`
	Disc            string   `json:"disc"`
	TrackNo         string   `json:"track_no"`
	Title           string   `json:"title"`
	Genres          string   `json:"genres"`
	Duration        float64  `json:"duration"`
	LUFS            *float64 `json:"lufs"`
	Peak            *float64 `json:"peak"`
	Embedding       []byte   `json:"embedding"` // float16[1280], little-endian
	Styles          []byte   `json:"styles"`    // float16[400]
	AnalyzerVersion int      `json:"analyzer_version"`
}

// UpsertTracks inserts or replaces tracks in one transaction and marks them present.
func (s *Store) UpsertTracks(ctx context.Context, tracks []Track) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO tracks
		(track_id, path, artist, album_path, album_folder, size, mtime, album, year, kind, disc, track_no, title, genres,
		 duration, lufs, peak, embedding, styles, analyzer_version, present, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,?)
		ON CONFLICT(track_id) DO UPDATE SET
		 path=excluded.path, artist=excluded.artist, album_path=excluded.album_path,
		 album_folder=excluded.album_folder, size=excluded.size, mtime=excluded.mtime, album=excluded.album,
		 year=excluded.year, kind=excluded.kind, disc=excluded.disc, track_no=excluded.track_no,
		 title=excluded.title, genres=excluded.genres, duration=excluded.duration, lufs=excluded.lufs,
		 peak=excluded.peak, embedding=excluded.embedding, styles=excluded.styles,
		 analyzer_version=excluded.analyzer_version, present=1, updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	ts := now()
	for _, t := range tracks {
		t.Path, t.AlbumPath, t.AlbumFolder = RelPath(t.Path), RelPath(t.AlbumPath), RelPath(t.AlbumFolder)
		if t.AlbumFolder == "" {
			t.AlbumFolder = t.AlbumPath
		}
		if _, err := stmt.ExecContext(ctx, t.TrackID, t.Path, t.Artist, t.AlbumPath, t.AlbumFolder, t.Size, t.Mtime,
			t.Album, t.Year, t.Kind,
			t.Disc, t.TrackNo, t.Title, t.Genres, t.Duration, t.LUFS, t.Peak, t.Embedding, t.Styles,
			t.AnalyzerVersion, ts); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MarkPresent sets present=1 for exactly the given track IDs and present=0 for every other
// track. Rows are never deleted, so history keeps resolving after a file leaves the library.
func (s *Store) MarkPresent(ctx context.Context, ids []string) (gone int64, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TEMP TABLE IF NOT EXISTS keep(id TEXT PRIMARY KEY)"); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM keep"); err != nil {
		return 0, err
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO keep(id) VALUES (?)")
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if _, err := stmt.ExecContext(ctx, id); err != nil {
			stmt.Close()
			return 0, err
		}
	}
	stmt.Close()
	res, err := tx.ExecContext(ctx, "UPDATE tracks SET present = 0 WHERE present = 1 AND track_id NOT IN (SELECT id FROM keep)")
	if err != nil {
		return 0, err
	}
	gone, _ = res.RowsAffected()
	if _, err := tx.ExecContext(ctx, "UPDATE tracks SET present = 1 WHERE present = 0 AND track_id IN (SELECT id FROM keep)"); err != nil {
		return 0, err
	}
	return gone, tx.Commit()
}

// PresentTracks returns every present track, ordered by path.
func (s *Store) PresentTracks(ctx context.Context) ([]Track, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT track_id, path, artist, album_path, album_folder, size, mtime, album,
		year, kind, disc,
		track_no, title, genres, duration, lufs, peak, embedding, styles, analyzer_version
		FROM tracks WHERE present = 1 ORDER BY path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Track
	for rows.Next() {
		var t Track
		var lufs, peak sql.NullFloat64
		if err := rows.Scan(&t.TrackID, &t.Path, &t.Artist, &t.AlbumPath, &t.AlbumFolder, &t.Size, &t.Mtime, &t.Album,
			&t.Year, &t.Kind, &t.Disc,
			&t.TrackNo, &t.Title, &t.Genres, &t.Duration, &lufs, &peak, &t.Embedding, &t.Styles,
			&t.AnalyzerVersion); err != nil {
			return nil, err
		}
		if lufs.Valid {
			t.LUFS = &lufs.Float64
		}
		if peak.Valid {
			t.Peak = &peak.Float64
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RelPath turns a path as older analyzers sent it (M:\Artist\Album\file.mp3, Artist\Album) into the form the store
// keeps: relative to the music folder, with forward slashes.
func RelPath(p string) string {
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		p = p[3:]
	}
	return strings.Trim(strings.ReplaceAll(p, `\`, "/"), "/")
}
