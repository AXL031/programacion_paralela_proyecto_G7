package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"time"

	"github.com/proyecto-g7/transporte/internal/telemetry"
)

type workerResourceReport struct {
	Worker string           `json:"worker"`
	Sample telemetry.Sample `json:"sample"`
}

type benchmarkResource struct {
	Worker      string            `json:"worker"`
	Connected   bool              `json:"connected"`
	ActiveTasks int               `json:"active_tasks"`
	Sample      *telemetry.Sample `json:"sample,omitempty"`
}

func reportWorkerResources(ctx context.Context, client *http.Client, address, token, id string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	monitor := telemetry.New(ctx)
	const interval = 2 * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		// Report from the worker process even when all of its slots are busy.
		if !postWorkerResources(ctx, client, address, token, workerResourceReport{id, monitor.Sample()}) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func postWorkerResources(ctx context.Context, client *http.Client, address, token string, report workerResourceReport) bool {
	body, err := json.Marshal(report)
	if err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address+"/telemetry", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return true
	}
	resp.Body.Close()
	// A standalone or older coordinator can still run the work protocol.
	return resp.StatusCode != http.StatusNotFound
}

func (c *webComparison) resourceHandler(token string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "invalid benchmark token", http.StatusUnauthorized)
			return
		}
		var report workerResourceReport
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&report); err != nil || !report.Sample.Valid() {
			http.Error(w, "invalid resource sample", http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		worker, exists := c.workers[report.Worker]
		if !exists {
			http.Error(w, "worker must register before sending samples", http.StatusConflict)
			return
		}
		// Use coordinator time for freshness when the remote clock differs.
		worker.Seen = time.Now().UTC()
		report.Sample.At = worker.Seen
		worker.Sample = &report.Sample
		c.workers[report.Worker] = worker
		w.WriteHeader(http.StatusNoContent)
	}
}
