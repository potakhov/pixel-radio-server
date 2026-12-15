// Package backup snapshots the database every hour to BACKUP_DIR (say a NAS share): SQLite's WAL mode isn't safe on
// network file systems, so the live database stays on a local disk and only consistent copies go there.
package backup

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/store"
)

const (
	prefix     = "pixel-radio-"
	oldPrefix  = "ai-player-" // snapshots from before the rename, pruned the same way
	suffix     = ".db"
	stamp      = "20060102-1504"
	keepHourly = 48
	keepDaily  = 30
)

// Loop takes a snapshot now and then every hour until ctx ends.
func Loop(ctx context.Context, st *store.Store, dir string, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if err := Once(ctx, st, dir, time.Now().UTC()); err != nil {
			log.Error("backup failed", "dir", dir, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once writes one snapshot and prunes old ones.
func Once(ctx context.Context, st *store.Store, dir string, now time.Time) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := st.Snapshot(ctx, filepath.Join(dir, prefix+now.Format(stamp)+suffix)); err != nil {
		return err
	}
	return Prune(dir, now)
}

// Prune keeps the newest 48 snapshots, plus the first snapshot of each of the last 30 days.
func Prune(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type snap struct {
		name string
		at   time.Time
	}
	var snaps []snap
	for _, e := range entries {
		n := e.Name()
		rest, ok := strings.CutPrefix(n, prefix)
		if !ok {
			rest, ok = strings.CutPrefix(n, oldPrefix)
		}
		if !ok || !strings.HasSuffix(n, suffix) {
			continue
		}
		at, err := time.Parse(stamp, strings.TrimSuffix(rest, suffix))
		if err != nil {
			continue
		}
		snaps = append(snaps, snap{n, at})
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].at.After(snaps[j].at) })
	keep := map[string]bool{}
	for i, s := range snaps {
		if i < keepHourly {
			keep[s.name] = true
		}
	}
	days := map[string]string{} // day -> earliest snapshot that day
	for _, s := range snaps {
		if now.Sub(s.at) > keepDaily*24*time.Hour {
			continue
		}
		days[s.at.Format("20060102")] = s.name // iterating newest first, so the last write is the earliest
	}
	for _, n := range days {
		keep[n] = true
	}
	for _, s := range snaps {
		if !keep[s.name] {
			_ = os.Remove(filepath.Join(dir, s.name))
		}
	}
	return nil
}
