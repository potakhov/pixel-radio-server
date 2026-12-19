// Command pixel-radio is the radio server: personal stations over your own music library.
//
//	pixel-radio [serve]                 run the server (default)
//	pixel-radio user add NAME [-admin]  create an account (password from the terminal or stdin)
//	pixel-radio user passwd NAME        set a new password (signs the user out everywhere)
//	pixel-radio user list
//	pixel-radio simulate -station ID [-n 300] [-every 4m]   picks on a COPY of the DB, nothing is logged
//	pixel-radio catalog                 build the catalog page's data once and print what it found
//	pixel-radio replay -station ID [-v NAME=k=v,...] [-sweep]  weights judged against the station's real votes
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/potakhov/pixel-radio-server/internal/auth"
	"github.com/potakhov/pixel-radio-server/internal/backup"
	"github.com/potakhov/pixel-radio-server/internal/catalog"
	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/server"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration:", err)
		os.Exit(2)
	}
	args := os.Args[1:]
	if len(args) == 0 || args[0] == "serve" {
		if err := serve(cfg, log); err != nil {
			log.Error("fatal", "err", err)
			os.Exit(1)
		}
		return
	}
	if args[0] == "simulate" {
		if err := simulate(cfg, log, args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if args[0] == "catalog" {
		if err := catalogCheck(cfg, log); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if args[0] == "replay" {
		if err := replay(cfg, log, args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if args[0] == "user" {
		if err := userCmd(cfg, args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	fmt.Fprintf(os.Stderr, "unknown command %q (serve | user | simulate | replay | catalog)\n", args[0])
	os.Exit(2)
}

func serve(cfg config.Config, log *slog.Logger) error {
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()

	engine := radio.NewEngine(st, log)
	if err := engine.Reload(context.Background()); err != nil {
		if !errors.Is(err, radio.ErrNoLibrary) {
			return err
		}
		log.Warn("no library yet: the analyzer sends one after its first scan")
	}
	if created, err := cfg.EnsureWorkerToken(); err != nil {
		return fmt.Errorf("worker token: %w", err)
	} else if created {
		log.Info("made a worker token for the analyzer", "file", cfg.WorkerTokenFile)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.BackupDir != "" {
		go backup.Loop(ctx, st, cfg.BackupDir, log)
	}

	app := server.New(cfg, version, st, engine, log)
	if code, err := app.PrepareSetup(ctx); err != nil {
		return err
	} else if code != "" {
		log.Warn("no accounts yet: open the web page to create the first one (an admin) with this setup code", "code", code)
	}
	go app.ScanTimer(ctx)
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute, // keep-alive connections between requests
		MaxHeaderBytes:    64 << 10,
		// No ReadTimeout or WriteTimeout: audio streams and the analyzer's long poll run for minutes. Request
		// bodies get their own deadline (limitBody).
	}
	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", srv.Addr, "version", version, "music_root", cfg.MusicRoot, "data_dir", cfg.DataDir,
			"backups", cfg.BackupDir, "scan_interval", cfg.ScanInterval.String(), "scan_webhook", cfg.ScanToken != "",
			"trusted_proxies", len(cfg.TrustedProxies))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

func userCmd(cfg config.Config, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: user add NAME [-admin] | user passwd NAME | user list")
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	ctx := context.Background()

	switch args[0] {
	case "list":
		users, err := st.Users(ctx)
		if err != nil {
			return err
		}
		for _, u := range users {
			var tags []string
			if u.IsAdmin {
				tags = append(tags, "admin")
			}
			extra := ""
			if len(tags) > 0 {
				extra = " (" + strings.Join(tags, ", ") + ")"
			}
			fmt.Printf("%d\t%s%s\n", u.ID, u.Name, extra)
		}
		return nil
	case "add", "passwd":
		fs := flag.NewFlagSet("user "+args[0], flag.ContinueOnError)
		admin := fs.Bool("admin", false, "make the user an admin")
		if len(args) < 2 {
			return fmt.Errorf("usage: user %s NAME", args[0])
		}
		name := strings.TrimSpace(args[1])
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		pw, err := readPassword()
		if err != nil {
			return err
		}
		hash, err := auth.HashPassword(pw)
		if err != nil {
			return err
		}
		if args[0] == "add" {
			if _, err := st.CreateUser(ctx, name, hash, *admin); err != nil {
				return err
			}
			fmt.Printf("created %s\n", name)
			return nil
		}
		if err := st.SetPassword(ctx, name, hash); err != nil {
			return err
		}
		fmt.Printf("password changed for %s; their sessions were signed out\n", name)
		return nil
	}
	return fmt.Errorf("unknown user command %q", args[0])
}

// readPassword prompts twice on a terminal, or reads one line from stdin when piped.
func readPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("no password on stdin")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	fmt.Fprint(os.Stderr, "password: ")
	a, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, "again: ")
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	if string(a) != string(b) {
		return "", errors.New("passwords don't match")
	}
	return string(a), nil
}

// simulate runs n picks for a station on a fresh, uncached state (real votes and account layer,
// a simulated clock) and prints the bucket mix and artist spread. Run it on a copy of the database.
func simulate(cfg config.Config, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("simulate", flag.ContinueOnError)
	id := fs.Int64("station", 0, "station ID")
	n := fs.Int("n", 300, "number of picks")
	every := fs.Duration("every", 4*time.Minute, "simulated time between picks (cooldowns are time-based)")
	weights := fs.String("w", "", "weights to change from production's, as replay -v: 'up_self=1,song_fatigue=0'")
	if err := fs.Parse(args); err != nil {
		return err
	}
	params, err := radio.DefaultParams().With(*weights)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	ctx := context.Background()
	engine := radio.NewEngine(st, log)
	if err := engine.Reload(ctx); err != nil {
		return err
	}
	station, err := findStation(ctx, st, *id)
	if err != nil {
		return err
	}
	state, acct, err := engine.Simulation(ctx, station, params)
	if err != nil {
		return err
	}
	lib := state.Lib()
	buckets := map[string]int{}
	artists := map[string]int{}
	byBucket := map[string]map[string]int{}
	var wild []string
	// repeats: songs already 👍 when picked, and tracks the station played before (in its history or this run)
	history, err := st.StationHistory(ctx, station.ID, "")
	if err != nil {
		return err
	}
	heard := map[string]bool{}
	for _, e := range history {
		if e.Type == "play_start" {
			heard[e.TrackID] = true
		}
	}
	const window = 100
	type repeats struct{ liked, heard, n int }
	var windows []repeats
	terms := map[string][]radio.Why{}
	clock := time.Now()
	done := 0
	for i := 0; i < *n; i++ {
		clock = clock.Add(*every)
		idx, why, err := state.Next(clock, acct)
		if err != nil {
			fmt.Printf("stopped after %d picks: %v\n", i, err)
			break
		}
		done++
		if i%window == 0 {
			windows = append(windows, repeats{})
		}
		w := &windows[len(windows)-1]
		w.n++
		id := lib.Tracks[idx].ID
		g := "other"
		if state.Vote(id) > 0 {
			w.liked++
			g = "liked"
		}
		terms[g+" "+why.Bucket] = append(terms[g+" "+why.Bucket], why)
		if heard[id] {
			w.heard++
		}
		heard[id] = true
		a := lib.Tracks[idx].Artist
		buckets[why.Bucket]++
		artists[a]++
		if byBucket[why.Bucket] == nil {
			byBucket[why.Bucket] = map[string]int{}
		}
		byBucket[why.Bucket][a]++
		if why.Bucket == "wildcard" && len(wild) < 12 {
			path := why.Via
			if why.Through != "" {
				path += " → " + why.Through
			}
			wild = append(wild, fmt.Sprintf("%s — %s (link %.2f via %s)", a, lib.Tracks[idx].Title, why.Link, path))
		}
	}
	fmt.Printf("station %q (adventure %.2f, seed share %.2f): %d picks, %d distinct artists\n",
		station.Name, station.Knobs.Adventure, station.Knobs.SeedShare, done, len(artists))
	for _, b := range []string{"seed", "explore", "wildcard"} {
		fmt.Printf("  %-8s %3d picks, %3d artists\n", b, buckets[b], len(byBucket[b]))
	}
	type kv struct {
		k string
		v int
	}
	var top []kv
	for k, v := range artists {
		top = append(top, kv{k, v})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v || (top[i].v == top[j].v && top[i].k < top[j].k) })
	fmt.Print("  most played:")
	for i := 0; i < len(top) && i < 8; i++ {
		fmt.Printf(" %s %d;", top[i].k, top[i].v)
	}
	fmt.Println()
	if len(wild) > 0 {
		fmt.Println("  wild cards:")
		for _, w := range wild {
			fmt.Println("   ", w)
		}
	}
	fmt.Println("  repeats per", window, "picks (already 👍 when picked / played on this station before):")
	for k, w := range windows {
		fmt.Printf("    picks %4d-%-4d  liked %3d (%2.0f%%)  heard %3d (%2.0f%%)\n", k*window+1, k*window+w.n,
			w.liked, 100*float64(w.liked)/float64(w.n), w.heard, 100*float64(w.heard)/float64(w.n))
	}
	fmt.Println("  mean score terms by group (liked = already 👍 when picked):")
	keys := make([]string, 0, len(terms))
	for k := range terms {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var s struct {
			total, seed, up, user, song float32
			rank                        int
		}
		for _, w := range terms[k] {
			s.total += w.Total
			s.seed += w.Seed
			s.up += w.Up
			s.user += w.User
			s.song += w.Song
			s.rank += w.TrackRank
		}
		n := float32(len(terms[k]))
		fmt.Printf("    %-16s n=%3d total %.3f seed %.3f up %.3f user %.3f song %.3f track rank %.1f\n", k, len(terms[k]),
			s.total/n, s.seed/n, s.up/n, s.user/n, s.song/n, float32(s.rank)/n)
	}
	return nil
}

// catalogCheck builds the catalog page's data from the database the way the server does and prints a summary.
func catalogCheck(cfg config.Config, log *slog.Logger) error {
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	engine := radio.NewEngine(st, log)
	if err := engine.Reload(context.Background()); err != nil {
		return err
	}
	t0 := time.Now()
	d := catalog.Build(engine.Library(), time.Now())
	fmt.Printf("%d artists, %d albums, %d tracks, %.1f GB in %s\n", d.Totals.Artists, d.Totals.Albums,
		d.Totals.Tracks, d.Totals.GB, time.Since(t0).Round(time.Millisecond))
	return nil
}
