package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/config"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, " ") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// replay scores a station's logged picks under other weights (radio.Engine.Replay) and prints how each
// variant would have ranked what was actually voted. Read-only; still, run it on a copy of the database.
func replay(cfg config.Config, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	id := fs.Int64("station", 0, "station ID")
	days := fs.Int("days", 90, "replay this many days of the log")
	base := fs.String("base", "default", "baseline weights: default | legacy")
	sweep := fs.Bool("sweep", false, "also try every weight at ×0.5 and ×1.5 of the baseline")
	picks := fs.Bool("picks", false, "list every judged pick")
	var vs multiFlag
	fs.Var(&vs, "v", "a variant, repeatable: NAME (a preset: default, legacy) or NAME=PRESET:k=v,k=v or NAME=k=v,k=v (on the baseline)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	ctx := context.Background()
	station, err := findStation(ctx, st, *id)
	if err != nil {
		return err
	}
	bp, ok := radio.Preset(*base)
	if !ok {
		return fmt.Errorf("unknown baseline %q", *base)
	}
	variants := []radio.ReplayVariant{{Name: *base, Params: bp}}
	for _, v := range vs {
		rv, err := parseVariant(v, bp)
		if err != nil {
			return err
		}
		variants = append(variants, rv)
	}
	if *sweep {
		vals := bp.Values()
		names := make([]string, 0, len(vals))
		for k := range vals {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			for _, f := range []float64{0.5, 1.5} {
				x := vals[k] * f
				if k == "explore_min_pool" {
					x = math.Round(x)
				}
				p, err := bp.With(fmt.Sprintf("%s=%g", k, x))
				if err != nil || x == vals[k] {
					continue // out of range, or a zero weight that scaling can't move
				}
				variants = append(variants, radio.ReplayVariant{Name: fmt.Sprintf("%s×%g", k, f), Params: p})
			}
		}
	}

	engine := radio.NewEngine(st, log)
	if err := engine.Reload(ctx); err != nil {
		return err
	}
	rep, err := engine.Replay(ctx, station, variants, time.Now().AddDate(0, 0, -*days))
	if err != nil {
		return err
	}
	printReplay(rep, *picks)
	return nil
}

func parseVariant(spec string, base radio.Params) (radio.ReplayVariant, error) {
	name, rest, hasSets := strings.Cut(spec, "=")
	if !hasSets {
		p, ok := radio.Preset(name)
		if !ok {
			return radio.ReplayVariant{}, fmt.Errorf("variant %q: unknown preset (and no weights given)", spec)
		}
		return radio.ReplayVariant{Name: name, Params: p}, nil
	}
	p := base
	if preset, sets, ok := strings.Cut(rest, ":"); ok {
		var known bool
		if p, known = radio.Preset(preset); !known {
			return radio.ReplayVariant{}, fmt.Errorf("variant %q: unknown preset %q", spec, preset)
		}
		rest = sets
	}
	p, err := p.With(rest)
	if err != nil {
		return radio.ReplayVariant{}, fmt.Errorf("variant %q: %w", spec, err)
	}
	return radio.ReplayVariant{Name: name, Params: p}, nil
}

func findStation(ctx context.Context, st *store.Store, id int64) (store.Station, error) {
	users, err := st.Users(ctx)
	if err != nil {
		return store.Station{}, err
	}
	for _, u := range users {
		if s, err := st.Station(ctx, u.ID, id); err == nil {
			return s, nil
		}
	}
	return store.Station{}, fmt.Errorf("station %d not found", id)
}

var verdictLabel = map[string]string{radio.VerdictUp: "👍", radio.VerdictDown: "👎",
	radio.VerdictEarlySkip: "early skip", radio.VerdictPlayed: "played"}

func printReplay(rep radio.ReplayReport, picks bool) {
	fmt.Printf("station %q since %s: %d picks logged, %d judged (%d gone from the library), baseline misses %d, %d ms\n",
		rep.Station, rep.Since[:10], rep.Logged, rep.Judged, rep.Unknown, rep.Missed, rep.TookMS)
	fmt.Print("  verdicts:")
	for _, c := range rep.Classes {
		fmt.Printf(" %s %d,", verdictLabel[c.Verdict], c.N)
	}
	fmt.Printf(" baseline %q median ranks:", rep.Variants[0].Name)
	for _, c := range rep.Classes {
		fmt.Printf(" %s %d,", verdictLabel[c.Verdict], c.MedianRank[0])
	}
	fmt.Println()
	order := make([]int, 0, len(rep.Variants)-1)
	for v := 1; v < len(rep.Variants); v++ {
		order = append(order, v)
	}
	sort.SliceStable(order, func(i, j int) bool { return rep.Net[order[i]] > rep.Net[order[j]] })
	if len(order) == 0 {
		return
	}
	fmt.Printf("\n  %-28s %7s %7s", "variant (vs baseline)", "net", "noise±")
	for _, c := range rep.Classes {
		fmt.Printf("  %16s", verdictLabel[c.Verdict]+" ×odds·rank")
	}
	fmt.Println()
	for _, v := range order {
		mark := " "
		if math.Abs(math.Log(rep.Net[v])) > math.Log(rep.Noise[v]) {
			mark = "*"
		}
		fmt.Printf("  %-28s %6.3f%s %7.3f", rep.Variants[v].Name, rep.Net[v], mark, rep.Noise[v])
		for _, c := range rep.Classes {
			fmt.Printf("  %9.3f %6d", c.Ratio[v], c.MedianRank[v])
		}
		fmt.Println()
	}
	fmt.Println("  net: 👍 tracks' odds against the rest that played; * = outside the noise band")
	if picks {
		fmt.Println()
		for _, p := range rep.Picks {
			fmt.Printf("  %s %-10s %-50.50s", p.At[5:16], verdictLabel[p.Verdict], p.Track.Artist+" — "+p.Track.Title)
			for v := range rep.Variants {
				fmt.Printf("  %.2e #%d", p.Prob[v], p.Rank[v])
			}
			fmt.Println()
		}
	}
}
