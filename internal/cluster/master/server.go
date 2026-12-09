package master

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"github.com/proyecto-g7/transporte/internal/cluster/protocol"
	"github.com/proyecto-g7/transporte/internal/domain"
	"github.com/proyecto-g7/transporte/internal/ml"
	"github.com/proyecto-g7/transporte/internal/telemetry"
	"github.com/proyecto-g7/transporte/internal/training"
	"net"
	"sort"
	"sync"
	"time"
)

type Repository interface {
	training.Repo
	Current(context.Context) (*domain.Manifest, error)
	Ping(context.Context) error
	Model(context.Context, string) (training.Artifact, error)
	TrainingRun(context.Context, string) (training.Run, error)
}
type Peer struct {
	ID, Session string
	Stream      *protocol.Stream
	Replies     chan protocol.Message
	Done        chan struct{}
	LastSeen    time.Time
	Tasks       int
	Busy        bool
	Telemetry   telemetry.Sample
}
type WorkerInfo struct {
	ID        string           `json:"worker_id"`
	Session   string           `json:"-"`
	LastSeen  time.Time        `json:"last_seen"`
	Tasks     int              `json:"accepted_tasks"`
	Busy      bool             `json:"busy"`
	Telemetry telemetry.Sample `json:"telemetry"`
}

type TopologyInfo struct {
	ID        string   `json:"id"`
	WorkerIDs []string `json:"worker_ids"`
	Available bool     `json:"available"`
}

var comparisonTopologies = []TopologyInfo{
	{ID: training.SequentialTopology, WorkerIDs: []string{}},
	{ID: training.LocalTopology, WorkerIDs: []string{"local-1", "local-2", "local-3"}},
	{ID: training.RemoteTopology, WorkerIDs: []string{"pc2", "pc3"}},
}

type Server struct {
	Repo                 Repository
	mu                   sync.Mutex
	peers                map[string]*Peer
	runs                 map[string]training.Run
	candidates           map[string]training.Candidate
	active               string
	ctx                  context.Context
	listener             net.Listener
	Monitor              *telemetry.Monitor
	Secret               string
	ComparisonEnabled    bool
	WorkerPrepareTimeout time.Duration
}

func New(ctx context.Context, repo Repository) *Server {
	return &Server{Repo: repo, ctx: ctx, peers: map[string]*Peer{}, runs: map[string]training.Run{}, candidates: map[string]training.Candidate{}, Monitor: telemetry.New(ctx), WorkerPrepareTimeout: 30 * time.Second}
}
func (s *Server) Serve(listener net.Listener) error {
	s.listener = listener
	stop := context.AfterFunc(s.ctx, func() {
		listener.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, p := range s.peers {
			p.Stream.Conn.Close()
		}
	})
	defer stop()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if s.ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.register(conn)
	}
}
func (s *Server) register(conn net.Conn) {
	stream := &protocol.Stream{Conn: conn}
	defer conn.Close()
	m, err := stream.Receive(10 * time.Second)
	if err != nil || m.Type != "register" || m.WorkerID == "" || len(m.WorkerID) > 128 {
		return
	}
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return
	}
	p := &Peer{ID: m.WorkerID, Session: hex.EncodeToString(token[:]), Stream: stream, Replies: make(chan protocol.Message, 8), Done: make(chan struct{}), LastSeen: time.Now().UTC()}
	s.mu.Lock()
	if _, exists := s.peers[p.ID]; exists {
		s.mu.Unlock()
		return
	}
	if err := s.send(p, protocol.Message{Type: "registered"}); err != nil {
		s.mu.Unlock()
		return
	}
	s.peers[p.ID] = p
	s.mu.Unlock()
	defer func() {
		close(p.Done)
		s.mu.Lock()
		if s.peers[p.ID] == p {
			delete(s.peers, p.ID)
		}
		s.mu.Unlock()
	}()
	for {
		m, err := stream.Receive(10 * time.Second)
		if err != nil {
			return
		}
		if m.WorkerID != p.ID || m.Session != p.Session {
			return
		}
		s.mu.Lock()
		p.LastSeen = time.Now().UTC()
		if m.Telemetry != nil && m.Telemetry.Valid() {
			p.Telemetry = *m.Telemetry
		}
		s.mu.Unlock()
		if m.Type == "heartbeat" {
			if err := s.send(p, protocol.Message{Type: "heartbeat_ack"}); err != nil {
				return
			}
			continue
		}
		if m.Type != "ready" && m.Type != "gradient" && m.Type != "error" {
			return
		}
		select {
		case p.Replies <- m:
		default:
			return
		}
	}
}
func (s *Server) send(p *Peer, m protocol.Message) error {
	m.WorkerID = p.ID
	m.Session = p.Session
	return p.Stream.Send(m)
}
func (s *Server) Workers() []WorkerInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []WorkerInfo{}
	for _, p := range s.peers {
		out = append(out, WorkerInfo{ID: p.ID, Session: p.Session, LastSeen: p.LastSeen, Tasks: p.Tasks, Busy: p.Busy, Telemetry: p.Telemetry})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func (s *Server) Run(id string) (training.Run, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[id]
	return r, ok
}

// Candidate returns the pre-selection SGD result for a completed or failed run.
// It is intentionally kept out of Run and Artifact so the public prediction
// contract and persisted model schema do not change.
func (s *Server) Candidate(id string) (training.Candidate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	candidate, ok := s.candidates[id]
	return candidate, ok
}
func (s *Server) Start(c ml.Config) (training.Run, error) {
	return s.StartRequest(training.Request{Config: c})
}

func (s *Server) Topologies() []TopologyInfo {
	if !s.ComparisonEnabled {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	topologies := append([]TopologyInfo(nil), comparisonTopologies...)
	for i := range topologies {
		topologies[i].Available = true
		for _, id := range topologies[i].WorkerIDs {
			if s.peers[id] == nil {
				topologies[i].Available = false
				break
			}
		}
	}
	return topologies
}

func (s *Server) peersFor(request training.Request) ([]*Peer, error) {
	if request.Topology == "" {
		if len(s.peers) < request.Workers {
			return nil, fmt.Errorf("need %d connected workers", request.Workers)
		}
		peers := make([]*Peer, 0, len(s.peers))
		for _, p := range s.peers {
			peers = append(peers, p)
		}
		sort.Slice(peers, func(i, j int) bool { return peers[i].ID < peers[j].ID })
		return peers[:request.Workers], nil
	}
	if !s.ComparisonEnabled {
		return nil, fmt.Errorf("training topologies are unavailable in this deployment")
	}
	for _, topology := range comparisonTopologies {
		if topology.ID != request.Topology {
			continue
		}
		peers := make([]*Peer, 0, len(topology.WorkerIDs))
		for _, id := range topology.WorkerIDs {
			p := s.peers[id]
			if p == nil {
				return nil, fmt.Errorf("El worker %s debe estar conectado para este modo.", id)
			}
			peers = append(peers, p)
		}
		return peers, nil
	}
	return nil, fmt.Errorf("unknown training topology")
}

func (s *Server) StartRequest(request training.Request) (training.Run, error) {
	if err := request.Validate(); err != nil {
		return training.Run{}, err
	}
	s.mu.Lock()
	if s.active != "" {
		s.mu.Unlock()
		return training.Run{}, fmt.Errorf("another training is active")
	}
	peers, err := s.peersFor(request)
	if err != nil {
		s.mu.Unlock()
		return training.Run{}, err
	}
	mode := "distributed"
	if request.Topology == training.SequentialTopology {
		mode = "sequential"
	}
	id := training.NewID()
	r := training.Run{ID: id, Mode: mode, Topology: request.Topology, Status: "queued", Config: request.Config, StartedAt: time.Now().UTC(), Tasks: map[string]int{}}
	s.active = id
	s.runs[id] = r
	for _, p := range peers {
		p.Busy = true
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	err = s.Repo.SaveRun(ctx, r)
	cancel()
	if err != nil {
		s.mu.Lock()
		s.active = ""
		delete(s.runs, id)
		for _, p := range peers {
			p.Busy = false
		}
		s.mu.Unlock()
		return r, err
	}
	go s.execute(r, peers)
	return r, nil
}
func (s *Server) execute(initial training.Run, peers []*Peer) {
	ctx, cancel := context.WithTimeout(s.ctx, 20*time.Minute)
	defer cancel()
	c, id := initial.Config, initial.ID
	var a training.Artifact
	var r training.Run
	var candidate training.Candidate
	tasks := map[string]int{}
	var execStarted time.Time
	m, err := s.Repo.Current(ctx)
	if err == nil && m == nil {
		err = fmt.Errorf("no completed dataset")
	}
	if err == nil {
		execStarted = time.Now()
		factory := func(ctx context.Context, m domain.Manifest, e ml.Encoder, d ml.Dataset) (ml.Computer, []string, error) {
			ids := make([]string, len(peers))
			for i, p := range peers {
				ids[i] = p.ID
				tasks[p.ID] = 0
				if err := s.send(p, protocol.Message{Type: "prepare", RunID: id, Manifest: &m, Encoder: &e}); err != nil {
					return nil, nil, err
				}
			}
			prep, done := context.WithTimeout(ctx, s.WorkerPrepareTimeout)
			defer done()
			for _, p := range peers {
				reply, err := await(prep, p)
				if err != nil {
					return nil, nil, err
				}
				if reply.Type != "ready" || reply.RunID != id || reply.Count != len(d.Train) {
					return nil, nil, fmt.Errorf("invalid prepare acknowledgement from %s", p.ID)
				}
			}
			compute := func(ctx context.Context, step int, w []float64, indices []int) (ml.Gradient, error) {
				stepCtx, done := context.WithTimeout(ctx, time.Duration(c.TaskTimeoutSeconds)*time.Second)
				defer done()
				expected := map[int]int{}
				for i, p := range peers {
					start, end := len(indices)*i/len(peers), len(indices)*(i+1)/len(peers)
					if start == end {
						continue
					}
					expected[i] = end - start
					if err := s.send(p, protocol.Message{Type: "task", RunID: id, Step: step, TaskID: i, Attempt: 1, ModelVersion: step, Weights: w, Indices: indices[start:end]}); err != nil {
						return ml.Gradient{}, err
					}
				}
				total := ml.Gradient{Sum: make([]float64, len(w))}
				for i, p := range peers {
					count, ok := expected[i]
					if !ok {
						continue
					}
					reply, err := await(stepCtx, p)
					if err != nil {
						return total, err
					}
					if reply.Type != "gradient" || reply.RunID != id || reply.Step != step || reply.ModelVersion != step || reply.TaskID != i || reply.Attempt != 1 || reply.Gradient == nil {
						return total, fmt.Errorf("stale/duplicate/invalid gradient from %s", p.ID)
					}
					g := *reply.Gradient
					if err := ml.ValidateGradient(g, len(w), count); err != nil {
						return total, err
					}
					for j, v := range g.Sum {
						total.Sum[j] += v
					}
					total.Count += g.Count
					total.LossSum += g.LossSum
					tasks[p.ID]++
					s.mu.Lock()
					p.Tasks++
					s.mu.Unlock()
					if err := s.send(p, protocol.Message{Type: "ack", RunID: id, Step: step, TaskID: i}); err != nil {
						return total, err
					}
				}
				return total, nil
			}
			return compute, ids, nil
		}
		if initial.Mode == "sequential" {
			factory = training.SequentialComputer
		}
		a, r, candidate, err = training.Execute(ctx, *m, c, id, initial.Mode, factory, func(progress training.Run) {
			progress.Topology = initial.Topology
			progress.Tasks = copyTasks(tasks)
			s.mu.Lock()
			s.runs[id] = progress
			s.mu.Unlock()
		})
		if candidate.RunID != "" {
			candidate.Workers = append([]string{}, r.Workers...)
			candidate.TasksByWorker = copyTasks(tasks)
			candidate.TotalSteps = r.Progress.TotalSteps
			s.mu.Lock()
			s.candidates[id] = candidate
			s.mu.Unlock()
		}
	}
	if r.ID == "" {
		r = initial
	}
	r.Topology = initial.Topology
	if err == nil {
		publishStarted := time.Now()
		err = s.Repo.Publish(ctx, a)
		r.PublicationSeconds = time.Since(publishStarted).Seconds()
	}
	if !execStarted.IsZero() {
		r.TotalSeconds = time.Since(execStarted).Seconds()
	}
	r.Status = "completed"
	r.CompletedAt = time.Now().UTC()
	r.ArtifactVersion = a.Version
	r.Tasks = copyTasks(tasks)
	if err != nil {
		r.Status = "failed"
		r.Error = err.Error()
		r.ArtifactVersion = ""
		for _, p := range peers {
			p.Stream.Conn.Close()
		}
	} else {
		if test, ok := a.Evaluation["test"]; ok {
			r.TestMetrics = &test.Model
		}
		for _, p := range peers {
			s.send(p, protocol.Message{Type: "stop", RunID: id})
		}
	}
	saveCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
	if e := s.Repo.SaveRun(saveCtx, r); e != nil {
		r.Status = "failed"
		r.Error = "persist final run: " + e.Error()
	}
	done()
	s.mu.Lock()
	s.runs[id] = r
	s.active = ""
	for _, p := range peers {
		p.Busy = false
	}
	s.mu.Unlock()
}
func await(ctx context.Context, p *Peer) (protocol.Message, error) {
	select {
	case <-ctx.Done():
		return protocol.Message{}, fmt.Errorf("worker %s timeout/cancellation: %w", p.ID, ctx.Err())
	case <-p.Done:
		return protocol.Message{}, fmt.Errorf("worker %s disconnected", p.ID)
	case m := <-p.Replies:
		if m.Type == "error" {
			return m, fmt.Errorf("worker %s: %s", p.ID, m.Error)
		}
		return m, nil
	}
}
func copyTasks(tasks map[string]int) map[string]int {
	out := map[string]int{}
	for k, v := range tasks {
		out[k] = v
	}
	return out
}
