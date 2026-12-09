package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/proyecto-g7/transporte/internal/domain"
	"github.com/proyecto-g7/transporte/internal/ml"
	"github.com/proyecto-g7/transporte/internal/telemetry"
)

var remoteWorkers = []string{"pc2", "pc3"}

const (
	workerFreshness    = 20 * time.Second
	latestEvidenceName = "benchmark-web-latest.json"
)

type webWorker struct {
	Slots  int
	Seen   time.Time
	Sample *telemetry.Sample
}

type controlRequest struct {
	Mode string `json:"mode,omitempty"`
}

type comparisonTimes struct {
	SlotsRequested  int            `json:"slots_requested"`
	SlotsByWorker   map[string]int `json:"slots_by_worker"`
	Seconds         float64        `json:"median_seconds"`
	WarmupSeconds   float64        `json:"warmup_seconds,omitempty"`
	MeasuredSeconds []float64      `json:"measured_seconds,omitempty"`
	Tasks           map[string]int `json:"tasks"`
	CompletedAt     string         `json:"completed_at,omitempty"`
	Rounds          []round        `json:"rounds,omitempty"`
}

type comparisonStatus struct {
	State                       string              `json:"state"`
	ActiveMode                  string              `json:"active_mode,omitempty"`
	Phase                       string              `json:"phase,omitempty"`
	ThreePCsStatus              string              `json:"three_pcs_status"`
	RemoteReady                 map[string]bool     `json:"remote_ready"`
	RemoteSlots                 map[string]int      `json:"remote_slots,omitempty"`
	LocalSlots                  int                 `json:"local_slots"`
	DeadlinePerModalitySeconds  int                 `json:"deadline_per_modality_seconds"`
	Round                       int                 `json:"round"`
	Rounds                      int                 `json:"rounds"`
	Done                        int                 `json:"done"`
	Tasks                       int                 `json:"tasks"`
	Sequential                  *comparisonTimes    `json:"sequential,omitempty"`
	OnePC                       *comparisonTimes    `json:"one_pc,omitempty"`
	ThreePCs                    *comparisonTimes    `json:"three_pcs,omitempty"`
	LocalSpeedup                float64             `json:"local_speedup,omitempty"`
	ThreePCsSpeedup             float64             `json:"three_pcs_speedup,omitempty"`
	ThreePCsVsSequentialSpeedup float64             `json:"three_pcs_vs_sequential_speedup,omitempty"`
	Speedup                     float64             `json:"speedup,omitempty"`
	MetricsMatch                bool                `json:"metrics_match"`
	Evidence                    string              `json:"evidence,omitempty"`
	Error                       string              `json:"error,omitempty"`
	Resources                   []benchmarkResource `json:"resources,omitempty"`
}

type evidenceReport struct {
	DatasetID                  string           `json:"dataset_id"`
	SnapshotSHA256             string           `json:"snapshot_sha256"`
	EpochsPerJob               int              `json:"epochs_per_job"`
	BatchSize                  int              `json:"batch_size"`
	Seed                       int64            `json:"seed"`
	JobsPerRound               int              `json:"jobs_per_round"`
	MeasuredRounds             int              `json:"measured_rounds"`
	DeadlinePerModalitySeconds int              `json:"deadline_per_modality_seconds"`
	SlotsLocalFullCapacity     int              `json:"slots_local_full_capacity"`
	GeneratedAt                string           `json:"generated_at"`
	Jobs                       []job            `json:"jobs"`
	Comparison                 comparisonStatus `json:"comparison"`
}

type webComparison struct {
	mu           sync.Mutex
	workers      map[string]webWorker
	state        comparisonStatus
	active       *benchmark
	manifest     domain.Manifest
	manifestPath string
	address      string
	token        string
	output       string
	jobs         []job
	epochs       int
	repeats      int
	deadline     time.Duration
	monitor      *telemetry.Monitor
}

func newWebComparison(listen, token, manifestPath, output string, manifest domain.Manifest, epochs, repeats int, deadline time.Duration) (*webComparison, error) {
	_, port, ok := strings.Cut(listen, ":")
	if !ok {
		return nil, fmt.Errorf("invalid listen address")
	}
	c := &webComparison{
		workers:      map[string]webWorker{},
		state:        comparisonStatus{State: "idle", ThreePCsStatus: "pending"},
		manifest:     manifest,
		manifestPath: manifestPath,
		address:      "http://127.0.0.1:" + port,
		token:        token,
		output:       output,
		jobs:         trainingGrid(epochs),
		epochs:       epochs,
		repeats:      repeats,
		deadline:     deadline,
	}
	c.loadLatestEvidence()
	return c, nil
}

func serveComparison(listen, token, controlToken, manifestPath, output string, manifest domain.Manifest, epochs, repeats int, deadline time.Duration) error {
	if len(controlToken) < 32 || epochs < 1 || epochs > 200 || repeats < 1 || deadline <= 0 {
		return fmt.Errorf("web benchmark requires MASTER_API_TOKEN, valid epochs, measured rounds and positive deadline")
	}
	comparison, err := newWebComparison(listen, token, manifestPath, output, manifest, epochs, repeats, deadline)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	comparison.monitor = telemetry.New(ctx)
	server := &http.Server{
		Addr:              listen,
		Handler:           comparison.handler(token, controlToken),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
	}
	return server.ListenAndServe()
}

func (c *webComparison) loadLatestEvidence() {
	if c.output == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(c.output, latestEvidenceName))
	if err != nil {
		return
	}
	var rep evidenceReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return
	}
	if rep.DatasetID != c.manifest.ID || rep.SnapshotSHA256 != c.manifest.Snapshot.SHA256 || len(rep.Jobs) != len(c.jobs) {
		return
	}
	st := rep.Comparison
	if st.Sequential == nil && st.OnePC == nil && st.ThreePCs == nil {
		return
	}
	st.State = "completed"
	st.ActiveMode = ""
	st.Phase = ""
	st.Error = ""
	if st.ThreePCs != nil {
		st.ThreePCsStatus = "completed"
	} else {
		st.ThreePCsStatus = "pending"
	}
	recomputeDerived(&st)
	c.state = st
}

func (c *webComparison) handler(token, controlToken string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /work", workHandler(token, c.work))
	mux.HandleFunc("POST /telemetry", c.resourceHandler(token))
	control := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+controlToken)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "Token interno requerido."})
			return
		}
		if r.Method == http.MethodPost {
			var req controlRequest
			if r.Body != nil {
				d := json.NewDecoder(io.LimitReader(r.Body, 4096))
				d.DisallowUnknownFields()
				if err := d.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
					w.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(w).Encode(map[string]string{"error": "Solicitud de benchmark inválida."})
					return
				}
			}
			mode := req.Mode
			if mode == "" {
				mode = "local"
			}
			if mode != "local" && mode != "three_pcs" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "Modalidad no soportada. Usa 'local' o 'three_pcs'."})
				return
			}
			if err := c.start(mode); err != nil {
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}
		json.NewEncoder(w).Encode(c.status())
	}
	mux.HandleFunc("GET /control", control)
	mux.HandleFunc("POST /control", control)
	return mux
}

func (c *webComparison) work(q request) (assignment, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if q.Worker == "local" {
		if c.active == nil {
			return assignment{Done: true}, nil
		}
		return c.active.work(q)
	}
	if !slices.Contains(remoteWorkers, q.Worker) {
		return assignment{}, fmt.Errorf("unexpected worker %q", q.Worker)
	}
	w, exists := c.workers[q.Worker]
	if q.Slots > 0 {
		if q.Snapshot != c.manifest.Snapshot.SHA256 || q.Slots > len(c.jobs) {
			return assignment{}, fmt.Errorf("snapshot or concurrency mismatch for %s", q.Worker)
		}
		if c.state.Phase == "three_pcs" && c.active != nil {
			return assignment{}, fmt.Errorf("benchmark already running for %s", q.Worker)
		}
		w.Slots = q.Slots
		w.Sample = nil
		exists = true
	}
	if !exists {
		return assignment{}, fmt.Errorf("restart worker %s to register again", q.Worker)
	}
	w.Seen = time.Now()
	c.workers[q.Worker] = w
	if c.active == nil || c.state.Phase != "three_pcs" {
		if q.Result != nil || q.Error != "" {
			return assignment{}, fmt.Errorf("the assigned run is no longer active")
		}
		return assignment{PollMillis: 600}, nil
	}
	a, err := c.active.work(q)
	// Remote clients can stay open for the next comparison.
	a.Done = false
	return a, err
}

func briefTimes(t *comparisonTimes) *comparisonTimes {
	if t == nil {
		return nil
	}
	cp := *t
	cp.Rounds = nil
	if t.SlotsByWorker != nil {
		cp.SlotsByWorker = maps.Clone(t.SlotsByWorker)
	}
	if t.Tasks != nil {
		cp.Tasks = maps.Clone(t.Tasks)
	}
	if t.MeasuredSeconds != nil {
		cp.MeasuredSeconds = slices.Clone(t.MeasuredSeconds)
	}
	return &cp
}

func (c *webComparison) status() comparisonStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.state
	state.Sequential = briefTimes(state.Sequential)
	state.OnePC = briefTimes(state.OnePC)
	state.ThreePCs = briefTimes(state.ThreePCs)
	state.RemoteReady = map[string]bool{}
	state.RemoteSlots = map[string]int{}
	activeTasks := map[string]int{}
	if c.active != nil {
		c.active.mu.Lock()
		state.Round = min(len(c.active.finished)+1, c.repeats+1)
		state.Done = len(c.active.results)
		if len(c.active.finished) == c.repeats+1 {
			state.Done = len(c.jobs)
		}
		for jobID, workerID := range c.active.assigned {
			if _, finished := c.active.results[jobID]; !finished {
				activeTasks[workerID]++
			}
		}
		c.active.mu.Unlock()
	}
	local := c.monitor.Sample()
	state.Resources = []benchmarkResource{{Worker: "local", Connected: true, ActiveTasks: activeTasks["local"], Sample: &local}}
	for _, id := range remoteWorkers {
		worker := c.workers[id]
		ready := time.Since(worker.Seen) <= workerFreshness
		state.RemoteReady[id] = ready
		if ready && worker.Slots > 0 {
			state.RemoteSlots[id] = worker.Slots
		}
		state.Resources = append(state.Resources, benchmarkResource{Worker: id, Connected: ready, ActiveTasks: activeTasks[id], Sample: worker.Sample})
	}
	localSlots, _ := resolveSlots(0, len(c.jobs))
	state.LocalSlots = localSlots
	state.DeadlinePerModalitySeconds = int(c.deadline.Seconds())
	state.Tasks, state.Rounds = len(c.jobs), c.repeats+1
	if state.State == "running" && state.Phase == "three_pcs" {
		state.ThreePCsStatus = "running"
	} else if state.ThreePCs != nil {
		state.ThreePCsStatus = "completed"
	} else {
		state.ThreePCsStatus = "pending"
	}
	return state
}

func (c *webComparison) start(mode string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.State == "running" {
		return fmt.Errorf("Ya hay una comparación en curso.")
	}
	switch mode {
	case "local":
		c.state.State = "running"
		c.state.ActiveMode = "local"
		c.state.Phase = "sequential"
		c.state.ThreePCsStatus = "pending"
		c.state.Sequential = nil
		c.state.OnePC = nil
		c.state.ThreePCs = nil
		c.state.LocalSpeedup = 0
		c.state.ThreePCsSpeedup = 0
		c.state.ThreePCsVsSequentialSpeedup = 0
		c.state.Speedup = 0
		c.state.MetricsMatch = false
		c.state.Error = ""
		go c.runLocal()
		return nil
	case "three_pcs":
		for _, id := range remoteWorkers {
			if time.Since(c.workers[id].Seen) > workerFreshness {
				return fmt.Errorf("Primero conecta el worker de benchmark %s.", id)
			}
		}
		c.state.State = "running"
		c.state.ActiveMode = "three_pcs"
		c.state.ThreePCs = nil
		c.state.ThreePCsSpeedup = 0
		c.state.ThreePCsVsSequentialSpeedup = 0
		c.state.Error = ""
		if c.state.OnePC == nil {
			c.state.Phase = "one_pc"
			c.state.ThreePCsStatus = "pending"
		} else {
			c.state.Phase = "three_pcs"
			c.state.ThreePCsStatus = "running"
		}
		go c.runThreePCs()
		return nil
	default:
		return fmt.Errorf("Modalidad inválida: %s", mode)
	}
}

func (c *webComparison) phase(name string, workers []string, requestedSlots int) (*comparisonTimes, error) {
	effectiveLocalSlots, err := resolveSlots(requestedSlots, len(c.jobs))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.deadline)
	defer cancel()

	b := &benchmark{
		jobs:       c.jobs,
		workers:    workers,
		snapshot:   c.manifest.Snapshot.SHA256,
		slots:      map[string]int{},
		roundCount: c.repeats + 1,
		assigned:   map[int]string{},
		results:    map[int]result{},
		done:       make(chan struct{}),
	}
	c.mu.Lock()
	for _, id := range workers[1:] {
		w := c.workers[id]
		if time.Since(w.Seen) > workerFreshness {
			c.mu.Unlock()
			return nil, fmt.Errorf("Se desconectó %s antes de iniciar las tres PCs.", id)
		}
		b.slots[id] = w.Slots
	}
	c.active, c.state.Phase = b, name
	if name == "three_pcs" {
		c.state.ThreePCsStatus = "running"
	}
	c.mu.Unlock()

	if err := train(ctx, c.manifest, c.manifestPath, c.address, c.token, "local", effectiveLocalSlots, false); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return nil, b.err
	}
	if len(b.finished) != c.repeats+1 {
		return nil, fmt.Errorf("No se completaron las rondas de %s.", name)
	}
	times := make([]float64, 0, c.repeats)
	tasks := map[string]int{}
	for _, r := range b.finished[1:] {
		times = append(times, r.Seconds)
		for _, res := range r.Results {
			tasks[res.Worker]++
		}
	}
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	median := (sorted[(len(sorted)-1)/2] + sorted[len(sorted)/2]) / 2
	return &comparisonTimes{
		SlotsRequested:  requestedSlots,
		SlotsByWorker:   maps.Clone(b.slots),
		Seconds:         median,
		WarmupSeconds:   b.finished[0].Seconds,
		MeasuredSeconds: times,
		Tasks:           tasks,
		CompletedAt:     time.Now().UTC().Format(time.RFC3339),
		Rounds:          b.finished,
	}, nil
}

func matchingMetrics(modalities ...*comparisonTimes) bool {
	var reference []result
	for _, m := range modalities {
		if m == nil || len(m.Rounds) == 0 {
			continue
		}
		if reference == nil {
			reference = m.Rounds[0].Results
		}
		for _, r := range m.Rounds {
			if len(r.Results) != len(reference) {
				return false
			}
			for _, j := range r.Results {
				if j.ID < 0 || j.ID >= len(reference) {
					return false
				}
				a, b := reference[j.ID].Validation, j.Validation
				if a.Examples != b.Examples || a.Examples <= 0 {
					return false
				}
				for _, delta := range []float64{a.MAE - b.MAE, a.RMSE - b.RMSE, a.LogLoss - b.LogLoss, a.ObjectiveLoss - b.ObjectiveLoss} {
					if !ml.Finite(delta) || math.Abs(delta) > 1e-9 {
						return false
					}
				}
			}
		}
	}
	return reference != nil
}

func recomputeDerived(st *comparisonStatus) {
	st.LocalSpeedup = 0
	st.ThreePCsSpeedup = 0
	st.ThreePCsVsSequentialSpeedup = 0
	st.Speedup = 0
	if st.Sequential != nil && st.OnePC != nil && st.OnePC.Seconds > 0 {
		st.LocalSpeedup = st.Sequential.Seconds / st.OnePC.Seconds
	}
	if st.OnePC != nil && st.ThreePCs != nil && st.ThreePCs.Seconds > 0 {
		st.ThreePCsSpeedup = st.OnePC.Seconds / st.ThreePCs.Seconds
	}
	if st.Sequential != nil && st.ThreePCs != nil && st.ThreePCs.Seconds > 0 {
		st.ThreePCsVsSequentialSpeedup = st.Sequential.Seconds / st.ThreePCs.Seconds
	}
	if st.ThreePCsSpeedup > 0 {
		st.Speedup = st.ThreePCsSpeedup
	} else if st.LocalSpeedup > 0 {
		st.Speedup = st.LocalSpeedup
	}
	st.MetricsMatch = matchingMetrics(st.Sequential, st.OnePC, st.ThreePCs)
}

func (c *webComparison) saveEvidenceLocked(prefix string) {
	localSlots, _ := resolveSlots(0, len(c.jobs))
	stCopy := c.state
	stCopy.LocalSlots = localSlots
	stCopy.DeadlinePerModalitySeconds = int(c.deadline.Seconds())
	stCopy.Tasks = len(c.jobs)
	stCopy.Rounds = c.repeats + 1
	filename := fmt.Sprintf("benchmark-web-%s-%s.json", prefix, time.Now().UTC().Format("20060102-150405.000000"))
	stCopy.Evidence = filename
	batchSize := 32768
	var seed int64 = 42
	if len(c.jobs) > 0 {
		batchSize = c.jobs[0].Config.BatchSize
		seed = c.jobs[0].Config.Seed
	}
	report := evidenceReport{
		DatasetID:                  c.manifest.ID,
		SnapshotSHA256:             c.manifest.Snapshot.SHA256,
		EpochsPerJob:               c.epochs,
		BatchSize:                  batchSize,
		Seed:                       seed,
		JobsPerRound:               len(c.jobs),
		MeasuredRounds:             c.repeats,
		DeadlinePerModalitySeconds: int(c.deadline.Seconds()),
		SlotsLocalFullCapacity:     localSlots,
		GeneratedAt:                time.Now().UTC().Format(time.RFC3339),
		Jobs:                       c.jobs,
		Comparison:                 stCopy,
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err == nil {
		err = os.MkdirAll(c.output, 0755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(c.output, filename), append(data, '\n'), 0644)
	}
	if err == nil {
		_ = os.WriteFile(filepath.Join(c.output, latestEvidenceName), append(data, '\n'), 0644)
		c.state.Evidence = filename
	} else {
		c.state.Error = "No se pudo guardar la evidencia: " + err.Error()
	}
}

func (c *webComparison) runLocal() {
	seq, err := c.phase("sequential", []string{"local"}, 1)
	var one *comparisonTimes
	if err == nil {
		c.mu.Lock()
		c.state.Sequential = seq
		c.mu.Unlock()
		one, err = c.phase("one_pc", []string{"local"}, 0)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = nil
	c.state.ActiveMode = ""
	c.state.Phase = ""
	c.state.Sequential = seq
	c.state.OnePC = one
	c.state.ThreePCsStatus = "pending"
	if err != nil {
		c.state.State = "failed"
		c.state.Error = err.Error()
		return
	}
	c.state.State = "completed"
	recomputeDerived(&c.state)
	c.saveEvidenceLocked("local")
}

func (c *webComparison) runThreePCs() {
	c.mu.Lock()
	needOnePC := c.state.OnePC == nil
	existingOne := c.state.OnePC
	c.mu.Unlock()

	var one = existingOne
	var err error
	if needOnePC {
		one, err = c.phase("one_pc", []string{"local"}, 0)
		if err == nil {
			c.mu.Lock()
			c.state.OnePC = one
			c.mu.Unlock()
		}
	}
	var three *comparisonTimes
	if err == nil {
		three, err = c.phase("three_pcs", []string{"local", "pc2", "pc3"}, 0)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = nil
	c.state.ActiveMode = ""
	c.state.Phase = ""
	c.state.OnePC = one
	c.state.ThreePCs = three
	if err != nil {
		c.state.State = "failed"
		c.state.Error = err.Error()
		if three == nil {
			c.state.ThreePCsStatus = "pending"
		}
		clear(c.workers)
		return
	}
	c.state.State = "completed"
	c.state.ThreePCsStatus = "completed"
	recomputeDerived(&c.state)
	c.saveEvidenceLocked("3pc")
}
