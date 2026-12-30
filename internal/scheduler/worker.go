package scheduler

import (
	"context"
	"harbor/internal/database"
	"harbor/internal/store"
	"log"
	"time"
)

type Worker struct{ Store *store.Store }

func (w Worker) Tick(ctx context.Context, now time.Time) error {
	_, e := w.Store.ClaimDueAndEnqueue(ctx, now, NextOccurrence)
	return e
}
func (w Worker) Run(ctx context.Context) error {
	health := time.NewTicker(time.Minute)
	defer health.Stop()
	w.checkHealth(ctx)
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-health.C:
			w.checkHealth(ctx)
		case now := <-tick.C:
			if e := w.Tick(ctx, now); e != nil {
				return e
			}
		}
	}
}

// Monitoring never schedules maintenance or changes a ship's running intent.
func (w Worker) checkHealth(ctx context.Context) {
	ships, err := w.Store.ListShips(ctx)
	if err != nil {
		return
	}
	for _, ship := range ships {
		if ctx.Err() != nil {
			return
		}
		missed, err := w.Store.MissedMaintenance(ctx, ship.ID)
		if err != nil {
			continue
		}
		var sample database.Sample
		if !ship.RecoveryBlocked && (ship.State == "running" || ship.State == "stopped" || ship.State == "failed") {
			sample, _ = database.Inspect(ship.PierPath, ship.State == "running")
		}
		warn, err := w.Store.Observe(ctx, ship.ID, sample, missed)
		if err == nil && warn {
			log.Printf("Ship %s needs attention. Review database health and skipped schedules in Maintenance.", ship.ID)
		}
	}
}
