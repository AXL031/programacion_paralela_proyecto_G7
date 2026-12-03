// benchmark-grid measures throughput for independent training configurations.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/proyecto-g7/transporte/internal/domain"
	"github.com/proyecto-g7/transporte/internal/ml"
)

type job struct {
	ID     int       `json:"id"`
	Config ml.Config `json:"config"`
}

type result struct {
	ID         int        `json:"id"`
	Worker     string     `json:"worker"`
	Seconds    float64    `json:"seconds"`
	Validation ml.Metrics `json:"validation"`
}

type round struct {
	Warmup  bool     `json:"warmup"`
	Seconds float64  `json:"seconds"`
	Results []result `json:"results"`
}

type request struct {
	Worker   string  `json:"worker"`
	Slots    int     `json:"slots,omitempty"`
	Snapshot string  `json:"snapshot,omitempty"`
	Round    int     `json:"round,omitempty"`
	Result   *result `json:"result,omitempty"`
	Error    string  `json:"error,omitempty"`
}

type assignment struct {
	Round int  `json:"round"`
	Job   *job `json:"job,omitempty"`
	Done  bool `json:"done,omitempty"`
}

type benchmark struct {
	mu         sync.Mutex
	jobs       []job
	workers    []string
	slots      map[string]int
	snapshot   string
	roundCount int
	finished   []round
	started    time.Time
	next       int
	assigned   map[int]string
	results    map[int]result
	done       chan struct{}
	err        error
}

func trainingGrid(epochs int) []job {
	var jobs []job
	for _, rate := range []float64{.03, .05, .08, .12, .16, .20} {
		for _, regularization := range []float64{0, 1e-6, 1e-5, 1e-4, 1e-3, 1e-2} {
			jobs = append(jobs, job{len(jobs), ml.Config{
				Epochs: epochs, BatchSize: 32768, LearningRate: rate, L2: regularization,
				Seed: 42, Workers: 1, TaskTimeoutSeconds: 10,
			}})
		}
	}
	return jobs
}

func (b *benchmark) handler(token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /work", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "invalid benchmark token", http.StatusUnauthorized)
			return
		}
		var q request
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		d.DisallowUnknownFields()
		if err := d.Decode(&q); err != nil {
			http.Error(w, "invalid work message", http.StatusBadRequest)
			return
		}
		a, err := b.work(q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(a)
	})
	return mux
}

func (b *benchmark) work(q request) (assignment, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !slices.Contains(b.workers, q.Worker) {
		return assignment{}, fmt.Errorf("unexpected worker %q", q.Worker)
	}
	if b.err != nil || len(b.finished) == b.roundCount {
		return assignment{Done: true}, nil
	}
	if q.Slots > 0 {
		if q.Snapshot != b.snapshot || q.Slots > len(b.jobs) {
			return assignment{}, fmt.Errorf("snapshot or concurrency mismatch for %s", q.Worker)
		}
		if _, present := b.slots[q.Worker]; present {
			return assignment{}, fmt.Errorf("worker %s already registered", q.Worker)
		}
		b.slots[q.Worker] = q.Slots
		fmt.Fprintf(os.Stderr, "%s ready with %d slots\n", q.Worker, q.Slots)
		return assignment{}, nil
	}
	if _, ready := b.slots[q.Worker]; !ready {
		return assignment{}, fmt.Errorf("worker %s is not ready", q.Worker)
	}
	if q.Error != "" {
		b.err = fmt.Errorf("%s: %s", q.Worker, q.Error)
		close(b.done)
		return assignment{Done: true}, nil
	}
	if q.Result != nil {
		if err := b.record(q); err != nil {
			return assignment{}, err
		}
		return assignment{Done: len(b.finished) == b.roundCount}, nil
	}
	if len(b.slots) != len(b.workers) || b.next == len(b.jobs) {
		return assignment{}, nil
	}
	// Each registered machine receives one candidate before filling the other slots.
	if b.next < len(b.workers) {
		for i := 0; i < b.next; i++ {
			if b.assigned[i] == q.Worker {
				return assignment{}, nil
			}
		}
	}
	if b.started.IsZero() {
		b.started = time.Now()
	}
	current := b.jobs[b.next]
	b.next++
	b.assigned[current.ID] = q.Worker
	return assignment{Round: len(b.finished), Job: &current}, nil
}

func (b *benchmark) record(q request) error {
	r := *q.Result
	if q.Round != len(b.finished) || b.assigned[r.ID] != q.Worker || r.Worker != q.Worker ||
		r.Seconds <= 0 || !ml.Finite(r.Seconds) || !ml.Finite(r.Validation.MAE) || !ml.Finite(r.Validation.RMSE) || r.Validation.Examples <= 0 {
		return fmt.Errorf("invalid result from %s", q.Worker)
	}
	if _, duplicate := b.results[r.ID]; duplicate {
		return fmt.Errorf("duplicate result %d", r.ID)
	}
	b.results[r.ID] = r
	if len(b.results) != len(b.jobs) {
		return nil
	}
	entry := round{Warmup: len(b.finished) == 0, Seconds: time.Since(b.started).Seconds()}
	for _, j := range b.jobs {
		entry.Results = append(entry.Results, b.results[j.ID])
	}
	b.finished = append(b.finished, entry)
	fmt.Fprintf(os.Stderr, "round %d complete: %.2f s\n", len(b.finished), entry.Seconds)
	b.started = time.Time{}
	b.next = 0
	clear(b.assigned)
	clear(b.results)
	if len(b.finished) == b.roundCount {
		close(b.done)
	}
	return nil
}

func coordinate(address, token, output string, manifest domain.Manifest, workers []string, epochs, repeats int, deadline time.Duration) error {
	uniqueWorkers := make(map[string]bool, len(workers))
	for _, id := range workers {
		if id == "" || uniqueWorkers[id] {
			return fmt.Errorf("expected distinct, nonempty worker IDs")
		}
		uniqueWorkers[id] = true
	}
	if len(workers) < 1 || len(workers) > 3 || repeats < 1 {
		return fmt.Errorf("use one to three worker IDs and at least one measured round")
	}
	b := &benchmark{
		jobs: trainingGrid(epochs), workers: workers, snapshot: manifest.Snapshot.SHA256,
		slots: map[string]int{}, roundCount: repeats + 1, assigned: map[int]string{}, results: map[int]result{}, done: make(chan struct{}),
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: b.handler(token), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	go server.Serve(ln)
	fmt.Fprintf(os.Stderr, "benchmark ready on %s. Waiting for %s\n", address, strings.Join(workers, ", "))
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	var failure error
	select {
	case <-b.done:
		failure = b.err
	case <-timer.C:
		failure = fmt.Errorf("benchmark deadline exceeded")
	}
	// Allow all worker slots to observe the terminal state.
	time.Sleep(time.Second)
	stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	server.Shutdown(stop)
	b.mu.Lock()
	defer b.mu.Unlock()
	report := map[string]any{"dataset_id": manifest.ID, "snapshot_sha256": b.snapshot, "jobs": b.jobs, "slots_by_worker": b.slots, "rounds": b.finished}
	if failure != nil {
		report["error"] = failure.Error()
		report["partial_results"] = b.results
	}
	content, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(output, append(content, '\n'), 0644); err != nil {
		return err
	}
	return failure
}

func requestWork(ctx context.Context, client *http.Client, address, token string, q request) (assignment, error) {
	data, err := json.Marshal(q)
	if err != nil {
		return assignment{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", address+"/work", bytes.NewReader(data))
	if err != nil {
		return assignment{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return assignment{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return assignment{}, fmt.Errorf("master %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var a assignment
	err = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&a)
	return a, err
}

func train(ctx context.Context, manifest domain.Manifest, path, address, token, id string, slots int) error {
	rows, err := ml.LoadSnapshot(ctx, filepath.Join(filepath.Dir(path), manifest.Snapshot.Path), manifest.Snapshot.SHA256)
	if err != nil {
		return err
	}
	encoder, err := ml.Fit(rows)
	if err != nil {
		return err
	}
	data, err := ml.Prepare(rows, encoder)
	if err != nil {
		return err
	}
	if len(data.Train) != int(manifest.Snapshot.Splits["train"]) || len(data.Validation) != int(manifest.Snapshot.Splits["validation"]) {
		return fmt.Errorf("prepared splits differ from manifest")
	}
	client := &http.Client{Timeout: 8 * time.Second}
	_, err = requestWork(ctx, client, address, token, request{Worker: id, Slots: slots, Snapshot: manifest.Snapshot.SHA256})
	if err != nil {
		return err
	}
	fmt.Printf("%s listo · %d ranuras, %d ejemplos de entrenamiento\n", id, slots, len(data.Train))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, slots)
	var wg sync.WaitGroup
	for range slots {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := trainSlot(ctx, client, address, token, id, encoder, data)
			if err != nil && !errors.Is(err, context.Canceled) {
				errs <- err
				cancel()
			}
		}()
	}
	wg.Wait()
	select {
	case err := <-errs:
		return err
	default:
		return nil
	}
}

func trainSlot(ctx context.Context, client *http.Client, address, token, id string, encoder ml.Encoder, data ml.Dataset) error {
	for {
		a, err := requestWork(ctx, client, address, token, request{Worker: id})
		if err != nil || a.Done {
			return err
		}
		if a.Job == nil {
			time.Sleep(80 * time.Millisecond)
			continue
		}
		start := time.Now()
		compute := func(ctx context.Context, _ int, weights []float64, indices []int) (ml.Gradient, error) {
			return ml.Compute(ctx, data.Train, weights, indices)
		}
		weights, _, err := ml.Train(ctx, data.Train, encoder, a.Job.Config, compute, nil)
		var evaluated ml.Evaluation
		if err == nil {
			evaluated, err = ml.Evaluate(data.Validation, weights)
		}
		if err != nil {
			requestWork(ctx, client, address, token, request{Worker: id, Error: err.Error()})
			return err
		}
		r := result{ID: a.Job.ID, Worker: id, Seconds: time.Since(start).Seconds(), Validation: evaluated.Model}
		reply, err := requestWork(ctx, client, address, token, request{Worker: id, Round: a.Round, Result: &r})
		if err != nil || reply.Done {
			return err
		}
	}
}

func run() error {
	mode := flag.String("mode", "worker", "master or worker")
	manifestPath := flag.String("manifest", "manifest.json", "path to dataset manifest")
	address := flag.String("address", "http://127.0.0.1:9010", "HTTP address of the master (worker mode)")
	listen := flag.String("listen", ":9010", "master listen address")
	id := flag.String("id", "local", "worker ID")
	nodes := flag.String("nodes", "local", "comma-separated worker IDs expected by the master")
	slots := flag.Int("slots", 0, "concurrent trainings on this PC (default: all logical CPUs, up to 36)")
	epochs := flag.Int("epochs", 120, "epochs per training")
	repeats := flag.Int("repeat", 3, "measured rounds following one warmup")
	output := flag.String("out", "grid-results.json", "master output file")
	deadline := flag.Duration("deadline", 25*time.Minute, "total time allowed to finish")
	flag.Parse()
	token := os.Getenv("G7_GRID_TOKEN")
	if len(token) < 24 {
		return fmt.Errorf("G7_GRID_TOKEN needs at least 24 characters")
	}
	content, err := os.ReadFile(*manifestPath)
	if err != nil {
		return err
	}
	var manifest domain.Manifest
	if err = json.Unmarshal(content, &manifest); err != nil {
		return err
	}
	if manifest.ID == "" || manifest.Status != "complete" || len(manifest.Snapshot.SHA256) != 64 {
		return fmt.Errorf("completed dataset manifest required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), *deadline)
	defer cancel()
	switch *mode {
	case "master":
		if *epochs < 1 || *epochs > 200 {
			return fmt.Errorf("epochs must be 1..200")
		}
		return coordinate(*listen, token, *output, manifest, strings.Split(*nodes, ","), *epochs, *repeats, *deadline)
	case "worker":
		if *slots == 0 {
			*slots = min(runtime.NumCPU(), 36)
		}
		if *slots < 1 || *slots > 36 {
			return fmt.Errorf("slots must be 1..36")
		}
		return train(ctx, manifest, *manifestPath, strings.TrimRight(*address, "/"), token, *id, *slots)
	default:
		return fmt.Errorf("mode must be master or worker")
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "benchmark-grid:", err)
		os.Exit(1)
	}
}
