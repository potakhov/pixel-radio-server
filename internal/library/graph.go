package library

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Edge is a listener-based similarity from one library artist to another (analyzer/graph.py).
type Edge struct {
	To int     // artist index
	W  float32 // 0..1
}

// OutsideEdge is a similar artist we don't have: shown, unlinked, on the artist page, and the raw material of
// the suggested artists on the Account page.
type OutsideEdge struct {
	Name string
	MBID string // MusicBrainz artist ID, when the graph knows it
	W    float32
}

// Graph holds the artist graph's in-library edges, which steer the picks, and each artist's edges to artists
// outside the library, for its artist page and for suggestions.
type Graph struct {
	Out      [][]Edge        // per artist: edges to other library artists, strongest first
	Outside  [][]OutsideEdge // per artist: artists we don't have, strongest first
	BuiltAt  string
	EdgesIn  int // edges within the library
	EdgesOut int // edges to artists we don't have
	Linked   int // library artists with at least one in-library edge
}

type graphWire struct {
	Version int    `json:"version"`
	BuiltAt string `json:"built_at"`
	Edges   []struct {
		From      string  `json:"from"`
		To        string  `json:"to"`
		InLibrary bool    `json:"in_library"`
		MBID      string  `json:"mbid"`
		W         float32 `json:"w"`
	} `json:"edges"`
}

// ParseGraph validates a graph document without a library (for the import endpoint).
func ParseGraph(b []byte) (int, int, error) {
	var w graphWire
	if err := json.Unmarshal(b, &w); err != nil {
		return 0, 0, err
	}
	if w.Version != 1 {
		return 0, 0, fmt.Errorf("graph: unsupported version %d", w.Version)
	}
	in := 0
	for _, e := range w.Edges {
		if e.W < 0 || e.W > 1 {
			return 0, 0, fmt.Errorf("graph: edge %s -> %s has weight %v", e.From, e.To, e.W)
		}
		if e.InLibrary {
			in++
		}
	}
	return in, len(w.Edges) - in, nil
}

// AttachGraph maps a graph document onto the library's artists. Edges are made symmetric
// (listeners of A play B means listeners of B play A, weakly), keeping the stronger direction.
func (lib *Library) AttachGraph(b []byte) error {
	var w graphWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	n := len(lib.Artists)
	best := make([]map[int]float32, n)
	for i := range best {
		best[i] = map[int]float32{}
	}
	g := &Graph{Out: make([][]Edge, n), Outside: make([][]OutsideEdge, n), BuiltAt: w.BuiltAt}
	for _, e := range w.Edges {
		if !e.InLibrary {
			g.EdgesOut++
			a, ok := lib.artistIdx[strings.ToLower(e.From)]
			_, have := lib.artistIdx[strings.ToLower(e.To)]
			if ok && !have && strings.TrimSpace(e.To) != "" {
				g.Outside[a] = append(g.Outside[a], OutsideEdge{e.To, e.MBID, e.W})
			}
			continue
		}
		a, ok1 := lib.artistIdx[strings.ToLower(e.From)]
		b, ok2 := lib.artistIdx[strings.ToLower(e.To)]
		if !ok1 || !ok2 || a == b {
			continue
		}
		g.EdgesIn++
		if e.W > best[a][b] {
			best[a][b] = e.W
		}
		if e.W > best[b][a] {
			best[b][a] = e.W
		}
	}
	for _, es := range g.Outside {
		sort.SliceStable(es, func(i, j int) bool { return es[i].W > es[j].W })
	}
	for a, m := range best {
		for b, wt := range m {
			g.Out[a] = append(g.Out[a], Edge{b, wt})
		}
		sortEdges(g.Out[a])
		if len(g.Out[a]) > 0 {
			g.Linked++
		}
	}
	lib.Graph = g
	return nil
}

func sortEdges(es []Edge) {
	for i := 1; i < len(es); i++ { // small lists: insertion sort, strongest first
		for j := i; j > 0 && es[j].W > es[j-1].W; j-- {
			es[j], es[j-1] = es[j-1], es[j]
		}
	}
}
