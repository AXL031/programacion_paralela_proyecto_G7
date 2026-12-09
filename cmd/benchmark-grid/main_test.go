package main

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/proyecto-g7/transporte/internal/domain"
	"github.com/proyecto-g7/transporte/internal/ml"
	"github.com/proyecto-g7/transporte/internal/telemetry"
)

func TestBenchmarkResourcesWhileWorkerIsBusy(t *testing.T) {
	manifest := domain.Manifest{Snapshot: domain.Snapshot{SHA256: "snapshot"}}
	const token = "worker-token-12345678901234567890"
	c, err := newWebComparison(":9010", token, "manifest.json", "", manifest, 1, 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.work(request{Worker: "pc2", Slots: 2, Snapshot: "snapshot"}); err != nil {
		t.Fatal(err)
	}
	c.state.State, c.state.Phase = "running", "three_pcs"
	c.active = &benchmark{assigned: map[int]string{0: "pc2", 1: "pc2"}, results: map[int]result{0: {ID: 0}}}
	h := c.handler(token, "control-token")
	send := func(worker, authorization string) int {
		t.Helper()
		body, err := json.Marshal(workerResourceReport{worker, telemetry.Sample{
			At: time.Now().Add(-time.Hour), CPUPercent: 175, RSSBytes: 128 * 1024 * 1024, Available: true,
		}})
		if err != nil {
			t.Fatal(err)
		}
		q := httptest.NewRequest(http.MethodPost, "/telemetry", bytes.NewReader(body))
		q.Header.Set("Authorization", "Bearer "+authorization)
		a := httptest.NewRecorder()
		h.ServeHTTP(a, q)
		return a.Code
	}
	if code := send("pc2", "invalid-token"); code != http.StatusUnauthorized {
		t.Fatalf("resource report without worker token returned %d", code)
	}
	if code := send("pc3", token); code != http.StatusConflict {
		t.Fatalf("resource report from unregistered worker returned %d", code)
	}
	if code := send("pc2", token); code != http.StatusNoContent {
		t.Fatalf("resource report during calculation returned %d", code)
	}
	status := c.status()
	pc2 := status.Resources[1]
	if !pc2.Connected || pc2.Worker != "pc2" || pc2.ActiveTasks != 1 || pc2.Sample == nil || pc2.Sample.CPUPercent != 175 || time.Since(pc2.Sample.At) > time.Second {
		t.Fatalf("unexpected resource status: %+v", pc2)
	}
	if status.Done != 1 || status.RemoteSlots["pc2"] != 2 || c.active.next != 0 {
		t.Fatalf("resource reporting changed the benchmark schedule: %+v", status)
	}
}

func TestBenchmarkWaitsForAllMachinesAndCreditsEachRound(t *testing.T) {
	b := &benchmark{
		jobs: trainingGrid(2)[:6], workers: []string{"local", "pc2", "pc3"},
		snapshot: "snapshot", slots: map[string]int{}, roundCount: 2,
		results: map[int]result{}, assigned: map[int]string{}, done: make(chan struct{}),
	}
	work := func(q request) assignment {
		t.Helper()
		a, err := b.work(q)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	work(request{Worker: "local", Slots: 6, Snapshot: "snapshot"})
	if a := work(request{Worker: "local"}); a.Job != nil {
		t.Fatal("run began while workers were still preparing their data")
	}
	work(request{Worker: "pc2", Slots: 2, Snapshot: "snapshot"})
	work(request{Worker: "pc3", Slots: 2, Snapshot: "snapshot"})
	for r := 0; r < 2; r++ {
		for i, id := range []string{"local", "pc2", "pc3", "local", "local", "pc2"} {
			a := work(request{Worker: id})
			if a.Job == nil || a.Round != r || a.Job.ID != i {
				t.Fatalf("unexpected assignment: %+v", a)
			}
			if i == 0 {
				if extra := work(request{Worker: id}); extra.Job != nil {
					t.Fatal("one worker took a second job before the others received one")
				}
			}
			work(request{Worker: id, Round: r, Result: &result{
				ID: a.Job.ID, Worker: id, Seconds: 1, Validation: ml.Metrics{Examples: 1, MAE: 1, RMSE: 1},
			}})
		}
	}
	if !work(request{Worker: "pc2"}).Done || len(b.finished) != 2 || !b.finished[0].Warmup || b.finished[1].Warmup {
		t.Fatalf("unexpected finished state: %+v", b.finished)
	}
}

func TestResolveSlots(t *testing.T) {
	s0, err := resolveSlots(0, 36)
	if err != nil || s0 < 1 || s0 > 36 {
		t.Fatalf("resolveSlots(0) = %d, %v", s0, err)
	}
	s1, err := resolveSlots(1, 36)
	if err != nil || s1 != 1 {
		t.Fatalf("resolveSlots(1) = %d, %v", s1, err)
	}
	if _, err := resolveSlots(-1, 36); err == nil {
		t.Fatal("expected error for negative slots")
	}
	if _, err := resolveSlots(37, 36); err == nil {
		t.Fatal("expected error for slots > jobCount")
	}
}

func TestWebComparisonControlModesAndPersistence(t *testing.T) {
	dir := t.TempDir()
	manifest := domain.Manifest{
		ID:       "ds-test",
		Status:   "complete",
		Snapshot: domain.Snapshot{SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	}
	c, err := newWebComparison(":9010", "worker-token-12345678901234567890", "manifest.json", dir, manifest, 120, 3, 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctrlToken := "control-token-123456789012345678901234567890"
	h := c.handler("worker-token-12345678901234567890", ctrlToken)

	// Starting three_pcs without remote workers must return 409 Conflict.
	req := httptest.NewRequest(http.MethodPost, "/control", bytes.NewBufferString(`{"mode":"three_pcs"}`))
	req.Header.Set("Authorization", "Bearer "+ctrlToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("three_pcs without remotes: got %d, body=%s", w.Code, w.Body.String())
	}

	// Simulate completed local modalities, save evidence, and verify reload + speedups.
	sampleRound := func(sec float64, worker string) round {
		res := make([]result, len(c.jobs))
		for i := range c.jobs {
			res[i] = result{ID: i, Worker: worker, Seconds: 1.0, Validation: ml.Metrics{Examples: 100, MAE: 1.25, RMSE: 3.5, LogLoss: 0.06, ObjectiveLoss: 0.05}}
		}
		return round{Seconds: sec, Results: res}
	}
	c.mu.Lock()
	c.state.State = "completed"
	c.state.ThreePCsStatus = "pending"
	c.state.Sequential = &comparisonTimes{
		SlotsRequested:  1,
		SlotsByWorker:   map[string]int{"local": 1},
		Seconds:         300.0,
		MeasuredSeconds: []float64{302, 300, 298},
		Tasks:           map[string]int{"local": 108},
		Rounds:          []round{sampleRound(310, "local"), sampleRound(302, "local"), sampleRound(300, "local"), sampleRound(298, "local")},
	}
	c.state.OnePC = &comparisonTimes{
		SlotsRequested:  0,
		SlotsByWorker:   map[string]int{"local": 16},
		Seconds:         50.0,
		MeasuredSeconds: []float64{51, 50, 49},
		Tasks:           map[string]int{"local": 108},
		Rounds:          []round{sampleRound(52, "local"), sampleRound(51, "local"), sampleRound(50, "local"), sampleRound(49, "local")},
	}
	recomputeDerived(&c.state)
	c.saveEvidenceLocked("local")
	c.mu.Unlock()

	if math.Abs(c.state.LocalSpeedup-6.0) > 1e-9 || !c.state.MetricsMatch {
		t.Fatalf("unexpected derived state: %+v", c.state)
	}

	// Reload into a fresh coordinator and verify local results persist while three_pcs stays pending.
	reloaded, err := newWebComparison(":9010", "worker-token-12345678901234567890", "manifest.json", dir, manifest, 120, 3, 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	st := reloaded.status()
	if st.Sequential == nil || st.OnePC == nil || st.ThreePCs != nil || st.ThreePCsStatus != "pending" {
		b, _ := json.Marshal(st)
		t.Fatalf("unexpected reloaded status: %s", b)
	}
	if math.Abs(st.LocalSpeedup-6.0) > 1e-9 || st.OnePC.SlotsByWorker["local"] != 16 || st.Sequential.SlotsByWorker["local"] != 1 {
		b, _ := json.Marshal(st)
		t.Fatalf("unexpected reloaded slots/speedup: %s", b)
	}
	// Adding three_pcs computes speedup vs one_pc and vs sequential.
	reloaded.mu.Lock()
	reloaded.state.ThreePCs = &comparisonTimes{
		SlotsRequested:  0,
		SlotsByWorker:   map[string]int{"local": 16, "pc2": 12, "pc3": 12},
		Seconds:         20.0,
		MeasuredSeconds: []float64{21, 20, 19},
		Tasks:           map[string]int{"local": 45, "pc2": 33, "pc3": 30},
		Rounds:          []round{sampleRound(22, "local"), sampleRound(21, "local"), sampleRound(20, "pc2"), sampleRound(19, "pc3")},
	}
	recomputeDerived(&reloaded.state)
	reloaded.mu.Unlock()
	if math.Abs(reloaded.state.ThreePCsSpeedup-2.5) > 1e-9 || math.Abs(reloaded.state.ThreePCsVsSequentialSpeedup-15.0) > 1e-9 || !reloaded.state.MetricsMatch {
		t.Fatalf("unexpected 3pc speedup: %+v", reloaded.state)
	}
}
