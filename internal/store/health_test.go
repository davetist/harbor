package store

import (
	"context"
	"encoding/json"
	"harbor/internal/database"
	"harbor/internal/model"
	"path/filepath"
	"testing"
	"time"
)

func TestMaintenanceStreakPerSchedule(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err = st.PutShip(ctx, model.Ship{ID: "a", PierPath: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	s := model.Schedule{ID: "a-roll", Kind: "roll", ShipID: "a", Enabled: true, NextDue: time.Now(), IntervalDays: 1, AnchorDate: "2026-01-01", LocalTime: "04:00", Timezone: "UTC"}
	if err = st.PutSchedule(ctx, s); err != nil {
		t.Fatal(err)
	}
	add := func(kind model.Operation, trigger, phase, reason string) {
		t.Helper()
		j := model.Job{ID: model.NewID(), ShipID: "a", ScheduleID: s.ID, Kind: kind, Trigger: trigger, Phase: phase, Error: reason}
		if trigger == "manual" {
			j.ScheduleID = ""
		}
		data, _ := json.Marshal(j)
		if _, err := st.db.ExecContext(ctx, "INSERT INTO jobs(id,ship_id,kind,trigger,phase,schedule_id,payload,sequence) VALUES(?,?,?,?,?,?,?,COALESCE((SELECT MAX(sequence)+1 FROM jobs),1))", j.ID, j.ShipID, kind, trigger, phase, j.ScheduleID, string(data)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(count int) {
		t.Helper()
		a, err := st.MissedMaintenance(ctx, "a")
		if err != nil || count == 0 && len(a) != 0 || count > 0 && (len(a) != 1 || a[0].Count != count || a[0].Kind != "roll" || a[0].Reason != "too large") {
			t.Fatalf("alerts %+v err %v", a, err)
		}
	}
	add("roll", "scheduled", "skipped", "too large")
	check(0)
	for i := 0; i < 105; i++ {
		add("start", "manual", "completed", "")
	}
	add("roll", "scheduled", "skipped", "too large")
	check(2)
	add("roll", "manual", "completed", "")
	check(0)
	add("roll", "scheduled", "skipped", "ship was intentionally stopped")
	add("roll", "scheduled", "skipped", "too large")
	check(0)
	add("roll", "scheduled", "skipped", "too large")
	check(2)
	s.Enabled = false
	if err = st.PutSchedule(ctx, s); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestObservationSurvivesReopenAndResets(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.PutShip(ctx, model.Ship{ID: "a", PierPath: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	s := database.Sample{Epoch: "0i2", Checked: time.Now(), Bytes: 1 << 30, MapBytes: 64 << 30}
	if warn, err := st.Observe(ctx, "a", s, nil); err != nil || warn {
		t.Fatal(warn, err)
	}
	st.Close()
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s.Checked = s.Checked.Add(20 * time.Minute)
	s.Bytes += 1 << 30
	if warn, err := st.Observe(ctx, "a", s, nil); err != nil || !warn {
		t.Fatal(warn, err)
	}
	if warn, err := st.Observe(ctx, "a", s, nil); err != nil || warn {
		t.Fatal("duplicate alert", warn, err)
	}
	s.Bytes = 64 << 20
	if _, err = st.Observe(ctx, "a", s, nil); err != nil {
		t.Fatal(err)
	}
	o, err := st.Observation(ctx, "a")
	if err != nil || o.Current.Warning() || len(o.Window) != 1 || o.Window[0].Bytes != s.Bytes {
		t.Fatal(o, err)
	}
}
