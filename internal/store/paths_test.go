package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestRelPath(t *testing.T) {
	for in, want := range map[string]string{
		`M:\ABBA\2005 Mix & Hits\01 - Megamix.mp3`: "ABBA/2005 Mix & Hits/01 - Megamix.mp3",
		`ABBA\2005 Mix & Hits`:                     "ABBA/2005 Mix & Hits",
		"ABBA/2005 Mix & Hits/":                    "ABBA/2005 Mix & Hits",
		"Album/track.flac":                         "Album/track.flac",
	} {
		if got := RelPath(in); got != want {
			t.Errorf("RelPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestPathMigration: a database from before the scanner (Windows catalog paths) comes out with relative paths and
// the album folders the library pages used.
func TestPathMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < 10; i++ { // the schema as it was before migration 11
		if _, err := db.ExecContext(ctx, migrations[i]); err != nil {
			t.Fatalf("migration %d: %v", i+1, err)
		}
	}
	if _, err := db.ExecContext(ctx, "PRAGMA user_version = 10"); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO tracks(track_id, path, artist, album_path, embedding, styles, analyzer_version, updated_at)
		VALUES (?, ?, 'a', ?, x'00', x'00', 2, '')`
	rows := [][3]string{
		{"t1", `M:\Arch Enemy\1996 Black Earth\1996 Black Earth Disc One\01 - Bury Me An Angel.mp3`, `Arch Enemy\1996 Black Earth\1996 Black Earth Disc One`},
		{"t2", `M:\ABBA\2005 Mix & Hits\01 - Megamix.mp3`, `ABBA\2005 Mix & Hits`},
		{"t3", `M:\Loose\track.mp3`, `Loose`},
	}
	for _, r := range rows {
		if _, err := db.ExecContext(ctx, ins, r[0], r[1], r[2]); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	want := map[string][3]string{
		"t1": {"Arch Enemy/1996 Black Earth/1996 Black Earth Disc One/01 - Bury Me An Angel.mp3", "Arch Enemy/1996 Black Earth/1996 Black Earth Disc One", "Arch Enemy/1996 Black Earth"},
		"t2": {"ABBA/2005 Mix & Hits/01 - Megamix.mp3", "ABBA/2005 Mix & Hits", "ABBA/2005 Mix & Hits"},
		"t3": {"Loose/track.mp3", "Loose", "Loose"},
	}
	r, err := st.db.QueryContext(ctx, "SELECT track_id, path, album_path, album_folder FROM tracks")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for r.Next() {
		var id, p, ap, af string
		if err := r.Scan(&id, &p, &ap, &af); err != nil {
			t.Fatal(err)
		}
		if w := want[id]; p != w[0] || ap != w[1] || af != w[2] {
			t.Errorf("%s: %q %q %q, want %q", id, p, ap, af, w)
		}
	}
}
