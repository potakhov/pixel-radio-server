package radio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Preset returns named weights: "default" (production) or "legacy" (before votes were split by range).
func Preset(name string) (Params, bool) {
	switch name {
	case "", "default":
		return DefaultParams(), true
	case "legacy":
		return LegacyParams(), true
	}
	return Params{}, false
}

// With returns p with the fields in spec changed: "w_up=0.7,down_floor=0.8" (the JSON names).
func (p Params) With(spec string) (Params, error) {
	patch := map[string]any{}
	for _, kv := range strings.Split(spec, ",") {
		if kv = strings.TrimSpace(kv); kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return p, fmt.Errorf("%q: want name=value", kv)
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return p, fmt.Errorf("%q: %v", kv, err)
		}
		patch[strings.TrimSpace(k)] = f
	}
	b, _ := json.Marshal(patch)
	return p.Patch(b)
}

// Patch returns p with the fields of a JSON object changed; unknown names are an error.
func (p Params) Patch(patch []byte) (Params, error) {
	dec := json.NewDecoder(bytes.NewReader(patch))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("weights: %v (known: %s)", err, strings.Join(ParamNames(), ", "))
	}
	return p, p.validate()
}

// ParamNames lists the JSON names of the tunable weights, knobs included.
func ParamNames() []string {
	var m map[string]any
	b, _ := json.Marshal(DefaultParams())
	_ = json.Unmarshal(b, &m)
	out := []string{"adventure", "seed_share"}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Values are the numeric weights by JSON name (knobs only when set).
func (p Params) Values() map[string]float64 {
	var m map[string]any
	b, _ := json.Marshal(p)
	_ = json.Unmarshal(b, &m)
	out := map[string]float64{}
	for k, v := range m {
		if f, ok := v.(float64); ok {
			out[k] = f
		}
	}
	return out
}

func (p Params) validate() error {
	for name, v := range map[string]float64{"track_tau": p.TrackTau, "explore_tau_min": p.ExploreTauMin, "wild_tau": p.WildTau} {
		if v <= 0 {
			return fmt.Errorf("%s must be above 0", name)
		}
	}
	if p.VoteHalfLife < 0 || p.WPlayed < 0 || p.UpSelf < 0 || p.SongFatigueDays < 0 {
		return fmt.Errorf("vote_half_life, w_played, up_self and song_fatigue_days can't be negative")
	}
	if p.SongFatigue < 0 || p.SongFatigue > 1 {
		return fmt.Errorf("song_fatigue must be in 0..1")
	}
	for name, v := range map[string]float64{"up_floor": p.UpFloor, "down_floor": p.DownFloor, "vote_floor": p.VoteFloor} {
		if v < 0 || v >= 1 {
			return fmt.Errorf("%s must be in 0..1", name)
		}
	}
	for name, v := range map[string]*float64{"adventure": p.Adventure, "seed_share": p.SeedShare} {
		if v != nil && (*v < 0 || *v > 1) {
			return fmt.Errorf("%s must be in 0..1", name)
		}
	}
	return nil
}
