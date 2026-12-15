package store

import (
	"context"
	"path/filepath"
	"testing"
)

// A database from before the digest was removed keeps its hidden artists, drops hidden albums and the digest switch.
func TestMigrateDigestAway(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "t.db")
	all := migrations
	migrations = all[:7]
	st, err := Open(path)
	migrations = all
	if err != nil {
		t.Fatal(err)
	}
	uid, err := st.CreateUser(ctx, "alex", "x", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE users SET digest_telegram = 1;
		INSERT INTO digest_hidden(user_id, kind, target, mbid, hidden_at) VALUES
		(?, 'artist', 'In Flames', 'm1', '2026-11-01T00:00:00Z'), (?, 'album', 'Opeth — Damnation', 'r1', '2026-11-02T00:00:00Z')`,
		uid, uid); err != nil {
		t.Fatal(err)
	}
	st.Close()

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hs, err := st.HiddenSuggestions(ctx, uid)
	if err != nil || len(hs) != 1 || hs[0].Name != "In Flames" || hs[0].MBID != "m1" {
		t.Fatalf("hidden after migration: %+v %v", hs, err)
	}
	if u, err := st.UserByName(ctx, "alex"); err != nil || u.ID != uid {
		t.Fatalf("user after migration: %+v %v", u, err)
	}

	// hide is idempotent and keeps the newest MBID; unhide lets it back
	for range 2 {
		if err := st.HideSuggestion(ctx, uid, Hidden{Name: " Amorphis ", MBID: "m2"}); err != nil {
			t.Fatal(err)
		}
	}
	if hs, _ := st.HiddenSuggestions(ctx, uid); len(hs) != 2 {
		t.Fatalf("after hide: %+v", hs)
	}
	if err := st.UnhideSuggestion(ctx, uid, "Amorphis"); err != nil {
		t.Fatal(err)
	}
	if hs, _ := st.HiddenSuggestions(ctx, uid); len(hs) != 1 || hs[0].Name != "In Flames" {
		t.Fatalf("after unhide: %+v", hs)
	}
}
