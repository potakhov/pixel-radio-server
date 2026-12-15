package server

import (
	"errors"
	"net/http"

	"github.com/potakhov/pixel-radio-server/internal/playlist"
	"github.com/potakhov/pixel-radio-server/internal/store"
)

// The queue: on-demand play, an album or a song without making a station or a playlist. It is a
// hidden playlist, one per account: the player plays it, votes in it and keeps its place with the playlist calls
// (/api/playlists/{id}/...), and these calls fill it. It stops at its end.

func (s *Server) queue(w http.ResponseWriter, r *http.Request) (store.Playlist, bool) {
	q, err := s.store.Queue(r.Context(), userFrom(r).ID)
	if err != nil {
		s.fail(w, err)
		return q, false
	}
	return q, true
}

func (s *Server) getQueue(w http.ResponseWriter, r *http.Request) {
	if q, ok := s.queue(w, r); ok {
		s.writePlaylist(w, r, http.StatusOK, q)
	}
}

// playQueue replaces the queue with songs and answers with it: Play ({"shuffle": false}) or Shuffle. "start" names
// the song to begin with (a song tapped on an album page); the rest of the album plays after it.
func (s *Server) playQueue(w http.ResponseWriter, r *http.Request) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
	var req struct {
		songsReq
		Shuffle bool   `json:"shuffle"`
		Start   string `json:"start"`
	}
	if !readJSON(w, r, &req, 256<<10) {
		return
	}
	add, name, ok := songsOf(w, lib, req.songsReq)
	if !ok {
		return
	}
	q, ok := s.queue(w, r)
	if !ok {
		return
	}
	rows, _ := playlist.New(lib, nil, add)
	q.Name, q.Shuffle, q.Cursor = name, req.Shuffle, store.PlaylistCursor{}
	if i, ok := lib.ByID[req.Start]; ok {
		q.Cursor.TrackID = lib.Tracks[i].ID
	}
	if _, err := s.store.SetPlaylist(r.Context(), q, rows); err != nil {
		s.fail(w, err)
		return
	}
	s.writePlaylist(w, r, http.StatusOK, q)
}

// addToQueue: Play next ({"next": true, "after": the row playing now}) or Add to queue (at the end). A song the queue
// already holds moves to its new place, unless it is the one playing.
func (s *Server) addToQueue(w http.ResponseWriter, r *http.Request) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
	var req struct {
		songsReq
		Next  bool  `json:"next"`
		After int64 `json:"after"`
	}
	if !readJSON(w, r, &req, 256<<10) {
		return
	}
	add, name, ok := songsOf(w, lib, req.songsReq)
	if !ok {
		return
	}
	q, ok := s.queue(w, r)
	if !ok {
		return
	}
	_, have, err := s.expand(r.Context(), lib, q.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// the song playing stays where it is, and isn't added again
	var now []playlist.Entry
	playing := false
	for _, e := range have {
		if e.Item == req.After && req.After != 0 {
			playing = true
			now = append(now, e)
		}
	}
	rows, _ := playlist.New(lib, now, add)
	adding := map[int32]bool{}
	for _, i := range add {
		adding[lib.Group[i]] = true
	}
	for _, e := range have {
		if e.Track >= 0 && adding[lib.Group[e.Track]] && e.Item != req.After {
			if err := s.store.DeletePlaylistItem(r.Context(), q.ID, e.Item); err != nil && !errors.Is(err, store.ErrNotFound) {
				s.fail(w, err)
				return
			}
		}
	}
	var made []store.PlaylistItem
	switch {
	case len(rows) == 0:
	case req.Next && (playing || req.After == 0):
		made, err = s.store.InsertPlaylistItems(r.Context(), q.ID, req.After, rows)
	default:
		made, err = s.store.AddPlaylistItems(r.Context(), q.ID, rows)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(have) == 0 {
		// the queue was empty: it is named after what fills it now
		q.Name = name
		if err := s.store.UpdatePlaylist(r.Context(), q); err != nil {
			s.fail(w, err)
			return
		}
	}
	ids := []int64{}
	for _, it := range made {
		ids = append(ids, it.ID)
	}
	writeJSON(w, http.StatusOK, addResult{Added: len(made), Items: ids})
}

// saveQueue makes a playlist of the queue's songs ({"name": ...}).
func (s *Server) saveQueue(w http.ResponseWriter, r *http.Request) {
	lib := s.lib(w)
	if lib == nil {
		return
	}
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
	q, ok := s.queue(w, r)
	if !ok {
		return
	}
	_, es, err := s.expand(r.Context(), lib, q.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []store.PlaylistItem
	for _, e := range es {
		if e.Track >= 0 {
			rows = append(rows, playlist.Item(lib, e.Track))
		}
	}
	if len(rows) == 0 {
		httpError(w, http.StatusBadRequest, "the queue is empty")
		return
	}
	p, err := s.store.CreatePlaylist(r.Context(), q.UserID, name)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.store.AddPlaylistItems(r.Context(), p.ID, rows); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

// clearQueue empties the queue: it played to its end, or the person cleared it.
func (s *Server) clearQueue(w http.ResponseWriter, r *http.Request) {
	q, ok := s.queue(w, r)
	if !ok {
		return
	}
	q.Name, q.Shuffle, q.Cursor = store.QueueName, false, store.PlaylistCursor{}
	if _, err := s.store.SetPlaylist(r.Context(), q, nil); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
