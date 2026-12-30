package server

import (
	"context"
	"encoding/json"
	"harbor/internal/database"
	"harbor/internal/model"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type compactSubmit struct{ calls int }

func (c *compactSubmit) Submit(_ context.Context, j model.JobRequest) (model.ID, error) {
	if j.Kind == "compact" && j.Trigger == "manual" {
		c.calls++
	}
	return "job", nil
}
func TestCompactConfirmationAndHealth(t *testing.T) {
	h := handler(t)
	a := &compactSubmit{}
	h.actions = a
	ctx := context.Background()
	s := model.Ship{ID: "a", State: "running", PierPath: t.TempDir()}
	if err := h.store.PutShip(ctx, s); err != nil {
		t.Fatal(err)
	}
	_, err := h.store.Observe(ctx, "a", database.Sample{Epoch: "0i1", Stale: 2, ReadersChecked: true, Checked: time.Now()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8789/api/v1/ships", nil))
	var views []shipView
	if json.Unmarshal(w.Body.Bytes(), &views) != nil || len(views) != 1 || views[0].Health == nil || views[0].Health.Database == nil || views[0].Health.Database.Stale != 2 {
		t.Fatal("missing health")
	}
	post := func(body string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "http://127.0.0.1:8789/api/v1/ships/a/compact", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
	}
	post("{}", 422)
	post(`{"confirm":true}`, 409)
	s = views[0].Ship
	s.State = "stopped"
	if err = h.store.PutShip(ctx, s); err != nil {
		t.Fatal(err)
	}
	post(`{"confirm":true,"path":"/tmp/other"}`, 422)
	post(`{"confirm":true}`, 202)
	if a.calls != 1 {
		t.Fatal(a.calls)
	}
}
