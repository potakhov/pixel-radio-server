package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/potakhov/pixel-radio-server/internal/library"
	"github.com/potakhov/pixel-radio-server/internal/playlist"
	"github.com/potakhov/pixel-radio-server/internal/radio"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// Playlists: a person's fixed lists. The server keeps the rows and expands them into songs; the
// player plays the list itself (in order or shuffled) and reports where it is.

// playlistSummary is a playlist in the list: its size and a few covers for the tile's mosaic.
type playlistSummary struct {
	store.Playlist
	Songs  int      `json:"songs"`
	Covers []string `json:"covers"` // up to 4 track IDs, from different albums
}

// playlistTrack is one song of a playlist as the player needs it.
type playlistTrack struct {
	Item     int64   `json:"item"`               // the row it comes from
	TrackID  string  `json:"track_id,omitempty"` // "" when the row's track is gone and nothing replaced it
	Artist   string  `json:"artist"`
	Title    string  `json:"title"`
	Album    string  `json:"album"`
	Year     string  `json:"year,omitempty"`
	Duration float64 `json:"duration"`
	GainDB   float64 `json:"gain_db"`
	Vote     float32 `json:"vote,omitempty"` // 1 👍, 2 👍👍, in this playlist
	Live     bool    `json:"live,omitempty"` // from a live artist row
	Replaced bool    `json:"replaced,omitempty"`
	Missing  bool    `json:"missing,omitempty"`
}

// playlistRow is a live artist row, for the group header in the list.
type playlistRow struct {
	ID     int64  `json:"id"`
	Artist string `json:"artist"`
	Songs  int    `json:"songs"`
	Hidden int    `json:"hidden"`
}

type playlistOut struct {
	store.Playlist
	Artists []playlistRow   `json:"artists"`
	Tracks  []playlistTrack `json:"tracks"`
}

func (s *Server) playlistParam(w http.ResponseWriter, r *http.Request) (store.Playlist, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpError(w, http.StatusBadRequest, "bad playlist id")
		return store.Playlist{}, false
	}
	p, err := s.store.Playlist(r.Context(), userFrom(r).ID, id)
	if err != nil {
		s.fail(w, err)
		return p, false
	}
	return p, true
}

func (s *Server) itemParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err != nil {
		httpError(w, http.StatusBadRequest, "bad item id")
		return 0, false
	}
	return id, true
}

func (s *Server) lib(w http.ResponseWriter) *library.Library {
	lib := s.engine.Library()
	if lib == nil {
		s.fail(w, radio.ErrNoLibrary)
	}
	return lib
}

// expand reads a playlist's rows and expands them. A track row whose track was replaced by another release is
// pointed at the replacement, so the next read finds it directly.
func (s *Server) expand(ctx context.Context, lib *library.Library, id int64) ([]store.PlaylistItem, []playlist.Entry, error) {
	items, err := s.store.PlaylistItems(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	hidden, err := s.store.PlaylistHidden(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	es := playlist.Expand(lib, items, hidden)
	for _, e := range es {
		if e.Replaced {
			if err := s.store.RepointPlaylistItem(ctx, e.Item, playlist.Item(lib, e.Track)); err != nil {
				return nil, nil, err
			}
		}
	}
	return items, es, nil
}

func validName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	return name, name != "" && utf8.RuneCountInString(name) <= 80
}

func (s *Server) listPlaylists(w http.ResponseWriter, r *http.Request) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
	ps, err := s.store.Playlists(r.Context(), userFrom(r).ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]playlistSummary, 0, len(ps))
	for _, p := range ps {
		_, es, err := s.expand(r.Context(), lib, p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		sum := playlistSummary{Playlist: p, Songs: len(es), Covers: []string{}}
		albums := map[int32]bool{}
		for _, e := range es {
			if e.Track >= 0 && !albums[lib.Album[e.Track]] && len(sum.Covers) < 4 {
				albums[lib.Album[e.Track]] = true
				sum.Covers = append(sum.Covers, lib.Tracks[e.Track].ID)
			}
		}
		out = append(out, sum)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createPlaylist(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req, 1<<10) {
		return
	}
	name, ok := validName(req.Name)
	if !ok {
		httpError(w, http.StatusBadRequest, "a playlist needs a name of up to 80 characters")
		return
	}
	p, err := s.store.CreatePlaylist(r.Context(), userFrom(r).ID, name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) getPlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	s.writePlaylist(w, r, http.StatusOK, p)
}

// writePlaylist answers with a playlist and its songs as the player plays them.
func (s *Server) writePlaylist(w http.ResponseWriter, r *http.Request, code int, p store.Playlist) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
	out, err := s.playlistView(r.Context(), lib, p)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, code, out)
}

func (s *Server) playlistView(ctx context.Context, lib *library.Library, p store.Playlist) (playlistOut, error) {
	items, es, err := s.expand(ctx, lib, p.ID)
	if err != nil {
		return playlistOut{}, err
	}
	// a like is the account's: show it wherever it was given (a station, another playlist, a kept like)
	likes, err := s.engine.LikedRecordings(ctx, p.UserID)
	if err != nil {
		return playlistOut{}, err
	}
	hidden, err := s.store.PlaylistHidden(ctx, p.ID)
	if err != nil {
		return playlistOut{}, err
	}
	out := playlistOut{Playlist: p, Artists: []playlistRow{}, Tracks: make([]playlistTrack, 0, len(es))}
	byID := map[int64]store.PlaylistItem{}
	rows := map[int64]int{}
	for _, it := range items {
		byID[it.ID] = it
		if it.Kind == "artist" {
			rows[it.ID] = len(out.Artists)
			out.Artists = append(out.Artists, playlistRow{ID: it.ID, Artist: it.Ref, Hidden: len(hidden[it.ID])})
		}
	}
	for _, e := range es {
		if e.Track < 0 {
			it := byID[e.Item]
			out.Tracks = append(out.Tracks, playlistTrack{Item: e.Item, Artist: it.Artist, Title: it.Title, Album: it.Album,
				Duration: it.Duration, Missing: true})
			continue
		}
		t := lib.Tracks[e.Track]
		pt := playlistTrack{Item: e.Item, TrackID: t.ID, Artist: t.Artist, Title: t.Title, Album: t.Album, Year: t.Year,
			Duration: t.Duration, GainDB: radio.Gain(t), Live: e.Live, Replaced: e.Replaced}
		pt.Vote = likes[lib.Group[e.Track]]
		if e.Live {
			out.Artists[rows[e.Item]].Songs++
		}
		out.Tracks = append(out.Tracks, pt)
	}
	return out, nil
}

func (s *Server) updatePlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	var req struct {
		Name    *string `json:"name"`
		Shuffle *bool   `json:"shuffle"`
	}
	if !readJSON(w, r, &req, 1<<10) {
		return
	}
	if req.Name != nil {
		name, ok := validName(*req.Name)
		if !ok {
			httpError(w, http.StatusBadRequest, "a playlist needs a name of up to 80 characters")
			return
		}
		p.Name = name
	}
	if req.Shuffle != nil {
		p.Shuffle = *req.Shuffle
	}
	if err := s.store.UpdatePlaylist(r.Context(), p); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) deletePlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	if p.Kind == "queue" {
		httpError(w, http.StatusBadRequest, "the queue can't be deleted; empty it with DELETE /api/queue")
		return
	}
	if err := s.store.DeletePlaylist(r.Context(), p.UserID, p.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.engine.ForgetAccount(p.UserID) // its 👍 leave the account profile
	w.WriteHeader(http.StatusNoContent)
}

// addToPlaylist adds songs: {"tracks": [...]}, {"album": "Artist\\YYYY Album"}, or {"artist": "Name"} (today's
// songs) with "live": true for a row that keeps up with the artist. What the playlist already plays is skipped.
func (s *Server) addToPlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	lib := s.lib(w)
	if lib == nil {
		return
	}
	var req struct {
		songsReq
		Live bool `json:"live"`
	}
	if !readJSON(w, r, &req, 256<<10) {
		return
	}
	items, have, err := s.expand(r.Context(), lib, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if req.Artist != "" && req.Live && len(req.Tracks) == 0 && req.Album == "" {
		a, ok := lib.ArtistIndex(req.Artist)
		if !ok {
			httpError(w, http.StatusNotFound, "no such artist")
			return
		}
		s.addLiveArtist(w, r, lib, p, items, have, lib.Artists[a])
		return
	}
	add, _, ok := songsOf(w, lib, req.songsReq)
	if !ok {
		return
	}
	rows, skipped := playlist.New(lib, have, add)
	ids := []int64{}
	if len(rows) > 0 {
		made, err := s.store.AddPlaylistItems(r.Context(), p.ID, rows)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, it := range made {
			ids = append(ids, it.ID)
		}
	}
	writeJSON(w, http.StatusOK, addResult{Added: len(rows), Skipped: skipped, Items: ids})
}

// songsReq names songs: {"tracks": [...]}, {"album": "Artist\YYYY Album"} or {"artist": "Name"} (the artist's songs,
// as playlist.ArtistSongs picks them).
type songsReq struct {
	Tracks []string `json:"tracks"`
	Album  string   `json:"album"`
	Artist string   `json:"artist"`
}

// songsOf finds the songs a request names, in their order, and a name for them (the album, the artist, the song).
func songsOf(w http.ResponseWriter, lib *library.Library, req songsReq) ([]int, string, bool) {
	var add []int
	var name string
	switch {
	case len(req.Tracks) > 0:
		if len(req.Tracks) > 5000 {
			httpError(w, http.StatusBadRequest, "too many tracks in one request")
			return nil, "", false
		}
		for _, id := range req.Tracks {
			i, ok := lib.ByID[id]
			if !ok {
				httpError(w, http.StatusBadRequest, "unknown track "+strconv.Quote(id))
				return nil, "", false
			}
			add = append(add, i)
		}
		name = lib.Tracks[add[0]].Title
		if len(add) > 1 {
			name = fmt.Sprintf("%d songs", len(add))
		}
	case req.Album != "":
		if add = playlist.AlbumTracks(lib, req.Album); len(add) == 0 {
			httpError(w, http.StatusNotFound, "no such album")
			return nil, "", false
		}
		name = lib.Tracks[add[0]].Album
	case req.Artist != "":
		a, ok := lib.ArtistIndex(req.Artist)
		if !ok {
			httpError(w, http.StatusNotFound, "no such artist")
			return nil, "", false
		}
		add, name = playlist.ArtistSongs(lib, a), lib.Artists[a]
	default:
		httpError(w, http.StatusBadRequest, "say what: tracks, album or artist")
		return nil, "", false
	}
	return add, name, true
}

// addResult says what an add did; Items are the new rows, so the player can undo it.
type addResult struct {
	Added   int     `json:"added"`
	Skipped int     `json:"skipped"`
	Items   []int64 `json:"items"`
}

// addLiveArtist adds a row that keeps up with an artist (at most one per artist and playlist).
func (s *Server) addLiveArtist(w http.ResponseWriter, r *http.Request, lib *library.Library, p store.Playlist,
	items []store.PlaylistItem, have []playlist.Entry, artist string) {
	for _, it := range items {
		if it.Kind == "artist" && strings.EqualFold(it.Ref, artist) {
			writeJSON(w, http.StatusOK, addResult{Skipped: len(playlist.ArtistSongs(lib, mustArtist(lib, artist))), Items: []int64{}})
			return
		}
	}
	made, err := s.store.AddPlaylistItems(r.Context(), p.ID, []store.PlaylistItem{{Kind: "artist", Ref: artist}})
	if err != nil {
		s.fail(w, err)
		return
	}
	_, after, err := s.expand(r.Context(), lib, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	songs := len(playlist.ArtistSongs(lib, mustArtist(lib, artist)))
	added := len(after) - len(have)
	writeJSON(w, http.StatusOK, addResult{Added: added, Skipped: songs - added, Items: []int64{made[0].ID}})
}

// removeItems deletes several rows at once ({"items": [...]}; an add's undo).
func (s *Server) removeItems(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	var req struct {
		Items []int64 `json:"items"`
	}
	if !readJSON(w, r, &req, 256<<10) {
		return
	}
	for _, id := range req.Items {
		if err := s.store.DeletePlaylistItem(r.Context(), p.ID, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.fail(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func mustArtist(lib *library.Library, name string) int {
	a, _ := lib.ArtistIndex(name)
	return a
}

// removeFromPlaylist deletes a row; ?track=ID on a live artist row hides just that song from it.
func (s *Server) removeFromPlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	item, ok := s.itemParam(w, r)
	if !ok {
		return
	}
	if track := r.URL.Query().Get("track"); track != "" {
		items, err := s.store.PlaylistItems(r.Context(), p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, it := range items {
			if it.ID == item && it.Kind == "artist" {
				if err := s.store.HidePlaylistTrack(r.Context(), item, track); err != nil {
					s.fail(w, err)
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		httpError(w, http.StatusNotFound, "no such artist row")
		return
	}
	if err := s.store.DeletePlaylistItem(r.Context(), p.ID, item); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) movePlaylistItem(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	item, ok := s.itemParam(w, r)
	if !ok {
		return
	}
	var req struct {
		After int64 `json:"after"` // the row it goes after; 0: first
	}
	if !readJSON(w, r, &req, 1<<10) {
		return
	}
	if err := s.store.MovePlaylistItem(r.Context(), p.ID, item, req.After); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// freezePlaylistItem turns a live artist row into its songs as they are now (hidden ones left out).
func (s *Server) freezePlaylistItem(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	item, ok := s.itemParam(w, r)
	if !ok {
		return
	}
	lib := s.lib(w)
	if lib == nil {
		return
	}
	_, es, err := s.expand(r.Context(), lib, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []store.PlaylistItem
	for _, e := range es {
		if e.Item == item && e.Live {
			rows = append(rows, playlist.Item(lib, e.Track))
		}
	}
	if len(rows) == 0 {
		httpError(w, http.StatusNotFound, "no such artist row, or nothing in it")
		return
	}
	if _, err := s.store.ReplacePlaylistItem(r.Context(), p.ID, item, rows); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"songs": len(rows)})
}

func (s *Server) setPlaylistCursor(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	var c store.PlaylistCursor
	if !readJSON(w, r, &c, 1<<10) {
		return
	}
	if err := s.store.SetPlaylistCursor(r.Context(), p.UserID, p.ID, c); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteKeptLike removes a like kept from a deleted station or playlist.
func (s *Server) deleteKeptLike(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if err := s.store.DeleteKeptLike(r.Context(), u.ID, r.PathValue("track")); err != nil {
		s.fail(w, err)
		return
	}
	s.engine.ForgetAccount(u.ID)
	w.WriteHeader(http.StatusNoContent)
}

var playlistEventTypes = map[string]bool{"play_start": true, "play_end": true, "skip": true, "up": true, "love": true, "unvote": true}

func (s *Server) playlistEvents(w http.ResponseWriter, r *http.Request) {
	p, ok := s.playlistParam(w, r)
	if !ok {
		return
	}
	var req []struct {
		Type    string   `json:"type"`
		TrackID string   `json:"track_id"`
		Pos     *float64 `json:"pos"`
		At      string   `json:"at"`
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
		if !playlistEventTypes[e.Type] {
			httpError(w, http.StatusBadRequest, "unknown event type "+strconv.Quote(e.Type))
			return
		}
		evs = append(evs, store.Event{PlaylistID: p.ID, UserID: p.UserID, TrackID: e.TrackID, Type: e.Type, Pos: e.Pos,
			TS: eventTime(e.At, time.Now())})
	}
	if len(evs) > 0 {
		if err := s.engine.RecordPlaylist(r.Context(), evs); err != nil {
			s.fail(w, err)
			return
		}
	}
	// clearing a like in a playlist clears it from the account (every station and playlist that holds it)
	for _, e := range evs {
		if e.Type == "unvote" {
			if err := s.engine.ClearLike(r.Context(), p.UserID, e.TrackID); err != nil {
				s.fail(w, err)
				return
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// playlistsContaining answers, for ?tracks=a,b,c, which of the user's playlists already play each track (the same
// recording from any release counts), for the ✓ marks in the library.
func (s *Server) playlistsContaining(w http.ResponseWriter, r *http.Request) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
	ps, err := s.store.Playlists(r.Context(), userFrom(r).ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	in := map[int32][]int64{} // recording group -> playlists
	for _, p := range ps {
		_, es, err := s.expand(r.Context(), lib, p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, e := range es {
			if e.Track >= 0 {
				g := lib.Group[e.Track]
				if n := len(in[g]); n == 0 || in[g][n-1] != p.ID {
					in[g] = append(in[g], p.ID)
				}
			}
		}
	}
	out := map[string][]int64{}
	for _, id := range strings.Split(r.URL.Query().Get("tracks"), ",") {
		if i, ok := lib.ByID[strings.TrimSpace(id)]; ok && len(in[lib.Group[i]]) > 0 {
			out[lib.Tracks[i].ID] = in[lib.Group[i]]
		}
	}
	writeJSON(w, http.StatusOK, out)
}
