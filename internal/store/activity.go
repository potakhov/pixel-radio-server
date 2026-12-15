package store

import (
	"context"
	"encoding/json"
)

// activityKeep is how many activity events are kept: months of runs at the analyzer's pace.
const activityKeep = 500

// Activity is one thing the analyzer reported: a run that started, finished or failed, a recovery, artists it
// couldn't confirm. Data is the event's JSON object, as the analyzer sent it.
type Activity struct {
	ID   int64           `json:"id"`
	At   string          `json:"at"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

// AddActivity records an event and drops the oldest past activityKeep. It returns the event's ID.
func (s *Store) AddActivity(ctx context.Context, kind string, data json.RawMessage) (int64, error) {
	res, err := s.db.ExecContext(ctx, "INSERT INTO activity(at, kind, data) VALUES (?,?,?)", now(), kind, string(data))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = s.db.ExecContext(ctx, "DELETE FROM activity WHERE id <= ?", id-activityKeep)
	return id, err
}

// ActivitySince lists events with an ID above after, oldest first, at most limit; after 0 with newest set lists
// the newest limit events instead (still oldest first).
func (s *Store) ActivitySince(ctx context.Context, after int64, limit int, newest bool) ([]Activity, error) {
	q := "SELECT id, at, kind, data FROM activity WHERE id > ? ORDER BY id LIMIT ?"
	if newest {
		q = "SELECT * FROM (SELECT id, at, kind, data FROM activity WHERE id > ? ORDER BY id DESC LIMIT ?) ORDER BY id"
	}
	rows, err := s.db.QueryContext(ctx, q, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		var data string
		if err := rows.Scan(&a.ID, &a.At, &a.Kind, &data); err != nil {
			return nil, err
		}
		a.Data = json.RawMessage(data)
		out = append(out, a)
	}
	return out, rows.Err()
}
