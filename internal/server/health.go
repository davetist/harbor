package server

import (
	"context"
	"harbor/internal/database"
	"harbor/internal/model"
	"harbor/internal/store"
	"time"
)

type shipView struct {
	model.Ship
	Health *healthView `json:"health,omitempty"`
}
type healthView struct {
	Database *database.Sample `json:"database,omitempty"`
	Missed   []store.Missed   `json:"missed,omitempty"`
	Tools    bool             `json:"tools"`
}

func (s *Server) withHealth(ctx context.Context, ship model.Ship, tools bool) shipView {
	h := &healthView{Tools: tools}
	observation, err := s.store.Observation(ctx, ship.ID)
	if err == nil && observation.Current.Epoch != "" && time.Since(observation.Current.Checked) <= 3*time.Minute {
		sample := observation.Current
		if ship.State != "running" {
			sample.ReadersChecked = false
			sample.Stale = 0
		}
		h.Database = &sample
	}
	h.Missed, err = s.store.MissedMaintenance(ctx, ship.ID)
	if err != nil {
		h.Missed = observation.Missed
	}
	return shipView{ship, h}
}
