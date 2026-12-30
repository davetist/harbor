package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"harbor/internal/database"
	"harbor/internal/model"
	"time"
)

type Missed struct {
	Kind   model.Operation `json:"kind"`
	Count  int             `json:"count"`
	Reason string          `json:"reason"`
}

// Only consecutive missed occurrences of the same enabled schedule count.
// Starts and unrelated jobs must not push the streak out of a history window.
func (s *Store) MissedMaintenance(ctx context.Context, id model.ID) ([]Missed, error) {
	schedules, err := s.ListSchedules(ctx, id)
	if err != nil {
		return nil, err
	}
	var alerts []Missed
	for _, sch := range schedules {
		if !sch.Enabled {
			continue
		}
		rows, err := s.db.QueryContext(ctx, `SELECT phase, json_extract(payload,'$.error') FROM jobs
   WHERE ship_id=? AND kind=? AND (schedule_id=? OR (trigger='manual' AND phase='completed'))
    AND phase IN ('skipped','failed','interrupted','completed') ORDER BY sequence DESC`, id, sch.Kind, sch.ID)
		if err != nil {
			return nil, err
		}
		a := Missed{Kind: sch.Kind}
		for rows.Next() {
			var phase, reason string
			if err = rows.Scan(&phase, &reason); err != nil {
				rows.Close()
				return nil, err
			}
			if phase != "skipped" || reason == "ship was intentionally stopped" || reason == "Meld skipped: snapshot is below the 512 MiB pressure threshold" {
				break
			}
			if a.Count == 0 {
				a.Reason = reason
			}
			a.Count++
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if a.Count >= 2 {
			alerts = append(alerts, a)
		}
	}
	return alerts, nil
}

type measurement struct {
	At    time.Time
	Bytes int64
}
type Observation struct {
	Current database.Sample
	Window  []measurement
	Missed  []Missed
}

func (s *Store) Observation(ctx context.Context, id model.ID) (Observation, error) {
	var o Observation
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT payload FROM ship_health WHERE ship_id=?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	err = json.Unmarshal([]byte(data), &o)
	return o, err
}

func (s *Store) Observe(ctx context.Context, id model.ID, sample database.Sample, missed []Missed) (bool, error) {
	prev, err := s.Observation(ctx, id)
	if err != nil {
		return false, err
	}
	// Keep at most an hour of minute samples. A fixed hourly baseline
	// could hide a burst that straddled the rollover.
	var window []measurement
	if sample.Epoch != "" && sample.Epoch == prev.Current.Epoch && sample.Bytes >= prev.Current.Bytes {
		for _, point := range prev.Window {
			age := sample.Checked.Sub(point.At)
			if age > 0 && age <= time.Hour {
				window = append(window, point)
			}
		}
	}
	if sample.Epoch != "" {
		window = append(window, measurement{sample.Checked, sample.Bytes})
	}
	if len(window) > 61 {
		window = window[len(window)-61:]
	}
	if len(window) > 0 {
		sample.Compare(database.Sample{Epoch: sample.Epoch, Checked: window[0].At, Bytes: window[0].Bytes})
	}
	o := Observation{Current: sample, Window: window, Missed: missed}
	data, err := json.Marshal(o)
	if err != nil {
		return false, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO ship_health(ship_id,payload) VALUES(?,?)
  ON CONFLICT(ship_id) DO UPDATE SET payload=excluded.payload`, id, string(data))
	last := prev.Current
	warn := sample.Stale > last.Stale || (sample.Rapid && !last.Rapid) || (sample.NearLimit && !last.NearLimit) || (sample.Bloated && !last.Bloated)
	for _, m := range missed {
		found := false
		for _, earlier := range prev.Missed {
			if earlier.Kind == m.Kind && earlier.Reason == m.Reason {
				found = true
				break
			}
		}
		if !found {
			warn = true
		}
	}
	return warn, err
}
