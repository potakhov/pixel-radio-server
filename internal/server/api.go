package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
	"github.com/potakhov/pixel-radio-server/internal/tags"
)

// ---------------------------------------------------------------- artists

type artistOut struct {
	Name   string   `json:"name"`
	Tracks int      `json:"tracks"`
	Styles []string `json:"styles"`
}

func (s *Server) artists(w http.ResponseWriter, r *http.Request) {
	lib := s.engine.Library()
	if lib == nil {
		s.fail(w, radio.ErrNoLibrary)
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out := []artistOut{}
	for a, name := range lib.Artists {
		if q != "" && !strings.Contains(strings.ToLower(name), q) {
			continue
		}
		out = append(out, artistOut{name, len(lib.ByArtist[a]), lib.ArtistStyles(a, 3)})
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------- stations

type stationOut struct {
	store.Station
	radio.StationInfo
}

func (s *Server) stationID(w http.ResponseWriter, r *http.Request) (store.Station, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpError(w, http.StatusBadRequest, "bad station id")
		return store.Station{}, false
	}
	st, err := s.store.Station(r.Context(), userFrom(r).ID, id)
	if err != nil {
		s.fail(w, err)
		return st, false
	}
	return st, true
}

func (s *Server) withInfo(ctx context.Context, st store.Station) stationOut {
	info, _ := s.engine.Info(ctx, st)
	return stationOut{st, info}
}

func (s *Server) listStations(w http.ResponseWriter, r *http.Request) {
	sts, err := s.store.Stations(r.Context(), userFrom(r).ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sts)
}

type stationReq struct {
	Name  *string      `json:"name"`
	Seeds []string     `json:"seeds"`
	Knobs *store.Knobs `json:"knobs"`
}

// validate canonicalizes seed names against the library and clamps knobs.
func (s *Server) validate(req stationReq, st *store.Station) error {
	if req.Seeds != nil {
		lib := s.engine.Library()
		if lib == nil {
			return radio.ErrNoLibrary
		}
		seen := map[string]bool{}
		var seeds []string
		for _, name := range req.Seeds {
			a, ok := lib.ArtistIndex(name)
			if !ok {
				return fmt.Errorf("unknown artist %q", name)
			}
			if canon := lib.Artists[a]; !seen[canon] {
				seen[canon] = true
				seeds = append(seeds, canon)
			}
		}
		if len(seeds) == 0 || len(seeds) > 20 {
			return errors.New("a station needs 1 to 20 seed artists")
		}
		st.Seeds = seeds
	}
	if req.Name != nil {
		st.Name = strings.TrimSpace(*req.Name)
	}
	if st.Name == "" && len(st.Seeds) > 0 {
		st.Name = st.Seeds[0] + " radio"
		if len(st.Seeds) > 1 {
			st.Name = st.Seeds[0] + " & friends"
		}
	}
	if len([]rune(st.Name)) > 80 {
		return errors.New("name is too long")
	}
	if req.Knobs != nil {
		k := *req.Knobs
		k.Adventure = clamp(k.Adventure, 0, 1)
		k.SeedShare = clamp(k.SeedShare, 0, 1)
		st.Knobs = k
	}
	return nil
}

func clamp(v, lo, hi float64) float64 { return max(lo, min(hi, v)) }

func (s *Server) createStation(w http.ResponseWriter, r *http.Request) {
	var req stationReq
	if !readJSON(w, r, &req, 16<<10) {
		return
	}
	st := store.Station{UserID: userFrom(r).ID, Knobs: store.DefaultKnobs()}
	if req.Seeds == nil {
		httpError(w, http.StatusBadRequest, "seeds are required")
		return
	}
	if err := s.validate(req, &st); err != nil {
		s.badRequest(w, err)
		return
	}
	st, err := s.store.CreateStation(r.Context(), st)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.withInfo(r.Context(), st))
}

func (s *Server) badRequest(w http.ResponseWriter, err error) {
	if errors.Is(err, radio.ErrNoLibrary) {
		s.fail(w, err)
		return
	}
	httpError(w, http.StatusBadRequest, err.Error())
}

func (s *Server) getStation(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stationID(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.withInfo(r.Context(), st))
}

func (s *Server) updateStation(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stationID(w, r)
	if !ok {
		return
	}
	var req stationReq
	if !readJSON(w, r, &req, 16<<10) {
		return
	}
	if err := s.validate(req, &st); err != nil {
		s.badRequest(w, err)
		return
	}
	st, err := s.store.UpdateStation(r.Context(), st)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.engine.Invalidate(st.ID)
	writeJSON(w, http.StatusOK, s.withInfo(r.Context(), st))
}

func (s *Server) deleteStation(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stationID(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteStation(r.Context(), st.UserID, st.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.engine.Invalidate(st.ID)
	s.engine.ForgetAccount(st.UserID) // its 👍 leave the account profile
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) next(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stationID(w, r)
	if !ok {
		return
	}
	req := struct {
		N int `json:"n"`
	}{N: 1}
	if r.ContentLength != 0 && !readJSON(w, r, &req, 1<<10) {
		return
	}
	req.N = max(1, min(req.N, 5))
	picks, err := s.engine.Next(r.Context(), st, req.N)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, picks)
}

var clientEvents = map[string]bool{"play_start": true, "play_end": true, "skip": true, "up": true, "love": true, "down": true,
	"unvote": true, "ban_artist": true, "unban_artist": true, "ban_song": true, "unban_song": true, "artist_adjust": true,
	"discard": true, "local_pick": true}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stationID(w, r)
	if !ok {
		return
	}
	var req []struct {
		Type    string   `json:"type"`
		TrackID string   `json:"track_id"`
		Pos     *float64 `json:"pos"`
		Artist  string   `json:"artist"`
		Value   float64  `json:"value"` // artist_adjust: -1..1 (0 clears)
		At      string   `json:"at"`    // when it happened (RFC 3339), for events a phone held while offline
	}
	if !readJSON(w, r, &req, 64<<10) {
		return
	}
	if len(req) > 100 {
		httpError(w, http.StatusBadRequest, "too many events in one batch")
		return
	}
	var evs []store.Event
	for _, e := range req {
		if !clientEvents[e.Type] {
			httpError(w, http.StatusBadRequest, "unknown event type "+strconv.Quote(e.Type))
			return
		}
		detail := e.Artist
		if e.Type == "artist_adjust" {
			if e.Artist == "" || e.Value < -1 || e.Value > 1 {
				httpError(w, http.StatusBadRequest, "artist_adjust needs an artist and a value in -1..1")
				return
			}
			b, _ := json.Marshal(radio.AdjustDetail{Artist: e.Artist, Value: e.Value})
			detail = string(b)
		}
		evs = append(evs, store.Event{StationID: st.ID, UserID: st.UserID, TrackID: e.TrackID, Type: e.Type,
			Pos: e.Pos, Detail: detail, TS: eventTime(e.At, time.Now())})
	}
	if len(evs) > 0 {
		if err := s.engine.Record(r.Context(), evs); err != nil {
			s.fail(w, err)
			return
		}
	}
	// the third 👎 on one artist here: offer to ban it (the player asks; nothing is banned without a click)
	if len(evs) > 0 && evs[len(evs)-1].Type == "down" {
		if artist, n, err := s.engine.BanSuggestion(r.Context(), st, evs[len(evs)-1].TrackID); err == nil && artist != "" {
			writeJSON(w, http.StatusOK, map[string]any{"suggest_ban": map[string]any{"artist": artist, "downs": n}})
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// maxEventAge bounds a client-supplied event time: a phone sends what it played offline once it is back online.
const maxEventAge = 7 * 24 * time.Hour

// eventTime is a client's "at" when it is a valid time in the past week; "" (the store uses now) otherwise, so a
// wrong clock can't date an event into the future or far back.
func eventTime(at string, now time.Time) string {
	if at == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil || t.After(now) || t.Before(now.Add(-maxEventAge)) {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// ---------------------------------------------------------------- tuning pages

func (s *Server) stationInsight(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stationID(w, r)
	if !ok {
		return
	}
	in, err := s.engine.StationInsight(r.Context(), st)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"station": st, "insight": in})
}

func (s *Server) accountInsight(w http.ResponseWriter, r *http.Request) {
	in, err := s.engine.AccountInsight(r.Context(), userFrom(r).ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

// canonicalOverride validates an override and canonicalizes its target against the library.
func (s *Server) canonicalOverride(o *store.Override) error {
	if !store.OverrideKinds[o.Kind] {
		return fmt.Errorf("unknown override kind %q", o.Kind)
	}
	lib := s.engine.Library()
	if lib == nil {
		return radio.ErrNoLibrary
	}
	if o.Kind == "ban_song" {
		if _, ok := lib.ByID[o.Target]; !ok {
			return errors.New("unknown track")
		}
		return nil
	}
	a, ok := lib.ArtistIndex(o.Target)
	if !ok {
		return fmt.Errorf("unknown artist %q", o.Target)
	}
	o.Target = lib.Artists[a]
	if o.Kind == "artist_adjust" && (o.Value < -1 || o.Value > 1) {
		return errors.New("adjustment must be in -1..1")
	}
	return nil
}

func (s *Server) setOverride(w http.ResponseWriter, r *http.Request) {
	var o store.Override
	if !readJSON(w, r, &o, 4<<10) {
		return
	}
	if err := s.canonicalOverride(&o); err != nil {
		s.badRequest(w, err)
		return
	}
	if err := s.engine.SetOverride(r.Context(), userFrom(r).ID, o); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteOverride(w http.ResponseWriter, r *http.Request) {
	o := store.Override{Kind: r.URL.Query().Get("kind"), Target: r.URL.Query().Get("target")}
	if err := s.canonicalOverride(&o); err != nil {
		s.badRequest(w, err)
		return
	}
	if err := s.engine.DeleteOverride(r.Context(), userFrom(r).ID, o.Kind, o.Target); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- media

func (s *Server) track(w http.ResponseWriter, r *http.Request) (library.Track, bool) {
	lib := s.engine.Library()
	if lib == nil {
		s.fail(w, radio.ErrNoLibrary)
		return library.Track{}, false
	}
	i, ok := lib.ByID[r.PathValue("id")]
	if !ok {
		httpError(w, http.StatusNotFound, "unknown track")
		return library.Track{}, false
	}
	return lib.Tracks[i], true
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	t, ok := s.track(w, r)
	if !ok {
		return
	}
	path := library.FilePath(s.cfg.MusicRoot, t.Path)
	f, err := os.Open(path)
	if err != nil {
		s.log.Warn("stream: open failed", "track", t.ID, "err", err)
		httpError(w, http.StatusNotFound, "file not available")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", audioType(path))
	// Track IDs are content hashes, so the bytes behind a URL never change; but keep it out of
	// shared caches (Cloudflare) all the same.
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, "", fi.ModTime(), f) // handles Range, If-Modified-Since, HEAD
}

// audioType is the Content-Type a player needs for the file.
func audioType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".m4a", ".mp4", ".m4b":
		return "audio/mp4"
	case ".flac":
		return "audio/flac"
	case ".ogg", ".oga":
		return "audio/ogg"
	case ".opus":
		return "audio/ogg; codecs=opus"
	}
	return "audio/mpeg"
}

var (
	coverNames  = []string{"cover.jpg", "cover.jpeg", "cover.png", "folder.jpg", "folder.jpeg", "folder.png", "front.jpg", "front.png"}
	parentNames = []string{"cover.jpg", "cover.jpeg", "cover.png", "front.jpg", "front.png"}
	discDirRE   = regexp.MustCompile(`(?i)^(cd|disc|disk|диск)\s*\d+`)
)

// cover serves a track's album cover (?w= for a thumbnail): a picture in the album's folder, else the one embedded in
// the file, else a cover beside a disc folder (CD 1). A parent folder's folder.jpg is the artist's photo, not a cover.
func (s *Server) cover(w http.ResponseWriter, r *http.Request) {
	t, ok := s.track(w, r)
	if !ok {
		return
	}
	file := library.FilePath(s.cfg.MusicRoot, t.Path)
	dir := filepath.Dir(file)
	if p := findFile(dir, coverNames); p != "" {
		s.serveImage(w, r, p)
		return
	}
	if p := s.embeddedCover(t.ID, file); p != "" {
		s.serveImage(w, r, p)
		return
	}
	names := parentNames
	if discDirRE.MatchString(filepath.Base(dir)) {
		names = coverNames
	}
	if p := findFile(filepath.Dir(dir), names); p != "" {
		s.serveImage(w, r, p)
		return
	}
	httpError(w, http.StatusNotFound, "no cover")
}

// embeddedCover is the picture embedded in the track's file, copied once to DATA_DIR/covers; "" when it has none.
func (s *Server) embeddedCover(id, file string) string {
	if v, ok := s.covers.Load(id); ok {
		return v.(string)
	}
	dir := filepath.Join(s.cfg.DataDir, "covers", id[:min(2, len(id))])
	for _, ext := range []string{".jpg", ".png"} {
		if p := filepath.Join(dir, id+ext); fileExists(p) {
			s.covers.Store(id, p)
			return p
		}
	}
	pic, err := tags.Cover(file)
	if err != nil {
		if !errors.Is(err, tags.ErrNone) {
			s.log.Warn("embedded cover", "track", id, "err", err)
			return "" // try again next time
		}
		s.covers.Store(id, "")
		return ""
	}
	ext := ".jpg"
	if pic.MIME == "image/png" {
		ext = ".png"
	}
	p := filepath.Join(dir, id+ext)
	if err := writeFileAtomic(p, pic.Data); err != nil {
		s.log.Warn("embedded cover: can't keep it", "track", id, "err", err)
		return ""
	}
	s.covers.Store(id, p)
	return p
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

func writeFileAtomic(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), "cover-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// ---------------------------------------------------------------- worker API (analyzer)

func (s *Server) importTracks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tracks []store.Track `json:"tracks"`
	}
	if !readJSON(w, r, &req, 128<<20) {
		return
	}
	for _, t := range req.Tracks {
		if t.TrackID == "" || t.Artist == "" || len(t.Embedding) != 2*library.RawDim || len(t.Styles) != 2*library.NStyles {
			httpError(w, http.StatusBadRequest, "malformed track "+strconv.Quote(t.Path))
			return
		}
	}
	if err := s.store.UpsertTracks(r.Context(), req.Tracks); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"upserted": len(req.Tracks)})
}

func (s *Server) importProjection(w http.ResponseWriter, r *http.Request) {
	body, err := readAll(w, r, 32<<20)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := library.ParseProjection(body); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.SetMeta(r.Context(), "projection", body); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// commitImport marks exactly the listed tracks present and reloads the library.
func (s *Server) commitImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Present []string `json:"present"`
	}
	if !readJSON(w, r, &req, 16<<20) {
		return
	}
	if len(req.Present) == 0 {
		httpError(w, http.StatusBadRequest, "refusing to mark every track gone")
		return
	}
	gone, err := s.store.MarkPresent(r.Context(), req.Present)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.engine.Reload(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	lib := s.engine.Library()
	writeJSON(w, http.StatusOK, map[string]any{"tracks": len(lib.Tracks), "artists": len(lib.Artists), "gone": gone})
}

// importGraph stores the analyzer's artist graph and reloads the library with it.
func (s *Server) importGraph(w http.ResponseWriter, r *http.Request) {
	body, err := readAll(w, r, 32<<20)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	in, out, err := library.ParseGraph(body)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.SetMeta(r.Context(), "artist_graph", body); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.engine.Reload(r.Context()); err != nil && !errors.Is(err, radio.ErrNoLibrary) {
		s.fail(w, err)
		return
	}
	linked := 0
	if lib := s.engine.Library(); lib != nil && lib.Graph != nil {
		linked = lib.Graph.Linked
	}
	writeJSON(w, http.StatusOK, map[string]int{"edges_in_library": in, "edges_outside": out, "linked_artists": linked})
}

func readAll(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	return io.ReadAll(limitBody(w, r, limit))
}
