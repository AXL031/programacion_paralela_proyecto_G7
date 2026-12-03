package main

import (
	"testing"

	"github.com/proyecto-g7/transporte/internal/ml"
)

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
