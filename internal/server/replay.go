package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/radio"
)

// replaySlots bounds concurrent replays: each one rebuilds a station's state once per judged pick.
var replaySlots = make(chan struct{}, 2)

// replay judges changed weights against the station's real votes (radio.Engine.Replay).
//
//	POST /api/stations/{id}/replay {"weights": {"w_up": 0.7, ...}, "days": 90}
//
// The variants are production's weights (the baseline), the weights given (when any) and the legacy vote
// model. The answer carries the report and every weight's production value, for the form.
func (s *Server) replay(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stationID(w, r)
	if !ok {
		return
	}
	var body struct {
		Weights json.RawMessage `json:"weights"`
		Days    int             `json:"days"`
	}
	if !readJSON(w, r, &body, 16<<10) {
		return
	}
	if body.Days <= 0 || body.Days > 90 {
		body.Days = 90
	}
	base := radio.DefaultParams()
	variants := []radio.ReplayVariant{{Name: "current", Params: base}}
	if len(body.Weights) > 0 && string(body.Weights) != "null" && string(body.Weights) != "{}" {
		p, err := base.Patch(body.Weights)
		if err != nil {
			httpError(w, http.StatusBadRequest, err.Error())
			return
		}
		variants = append(variants, radio.ReplayVariant{Name: "changed", Params: p})
	}
	variants = append(variants, radio.ReplayVariant{Name: "legacy", Params: radio.LegacyParams()})

	select {
	case replaySlots <- struct{}{}:
		defer func() { <-replaySlots }()
	default:
		httpError(w, http.StatusTooManyRequests, "another replay is running; try again in a moment")
		return
	}
	rep, err := s.engine.Replay(r.Context(), st, variants, time.Now().AddDate(0, 0, -body.Days))
	if errors.Is(err, radio.ErrNothingToReplay) {
		httpError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"report": rep, "defaults": base.Values(),
		"knobs": map[string]float64{"adventure": st.Knobs.Adventure, "seed_share": st.Knobs.SeedShare}})
}
