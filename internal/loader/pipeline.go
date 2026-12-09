package loader

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/proyecto-g7/transporte/internal/config"
	"github.com/proyecto-g7/transporte/internal/domain"
	"github.com/proyecto-g7/transporte/internal/features"
	"github.com/proyecto-g7/transporte/internal/storage"
)

const ProcessingVersion = "yellow-clean-v1"

func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func inputChecksums(inputs []config.InputFile) ([]domain.SourceFile, error) {
	sources := make([]domain.SourceFile, 0, len(inputs))
	seen := make(map[string]string, len(inputs))
	for _, input := range inputs {
		checksum, err := FileSHA256(input.Path)
		if err != nil {
			return nil, err
		}
		if input.SHA256File != "" {
			expected, err := os.ReadFile(input.SHA256File)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(string(expected)) != checksum {
				return nil, fmt.Errorf("source checksum mismatch: %s", input.Path)
			}
		}
		if previous, ok := seen[checksum]; ok {
			return nil, fmt.Errorf("duplicate source content: %s and %s", previous, input.Path)
		}
		seen[checksum] = input.Path
		sources = append(sources, domain.SourceFile{Name: filepath.Base(input.Path), SHA256: checksum})
	}
	return sources, nil
}

func combinedSourceChecksum(sources []domain.SourceFile) string {
	if len(sources) == 1 {
		return sources[0].SHA256
	}
	h := sha256.New()
	for _, source := range sources {
		io.WriteString(h, source.SHA256+"\n")
	}
	return hex.EncodeToString(h.Sum(nil))
}

var ErrReuseRejected = errors.New("completed dataset cannot be reused in fresh-load mode")

type RunOptions struct {
	// RejectReuse makes a completed dataset an error instead of returning its
	// historical manifest and statistics. Benchmarks must use a fresh load.
	RejectReuse bool
}

type Timings struct {
	PreparationSeconds *float64 `json:"preparation_seconds"`
	ComputeSeconds     *float64 `json:"compute_seconds"`
	EvaluationSeconds  *float64 `json:"evaluation_seconds"`
	PublicationSeconds *float64 `json:"publication_seconds"`
	TotalSeconds       float64  `json:"total_seconds"`
}

type Configuration struct {
	Workers           int    `json:"workers"`
	BlockRows         int    `json:"block_rows"`
	BatchRows         int    `json:"batch_rows"`
	GOMAXPROCS        int    `json:"gomaxprocs"`
	Storage           string `json:"storage"`
	Format            string `json:"format"`
	WindowMinutes     int    `json:"window_minutes"`
	ProcessingVersion string `json:"processing_version"`
}

type Result struct {
	Manifest      domain.Manifest `json:"manifest"`
	Reused        bool            `json:"reused"`
	Timings       Timings         `json:"timings"`
	Configuration Configuration   `json:"configuration"`
}

func seconds(d time.Duration) *float64 {
	v := d.Seconds()
	return &v
}

func Run(ctx context.Context, c config.Loader, store storage.Store) (Result, error) {
	return RunWithOptions(ctx, c, store, RunOptions{})
}

func RunWithOptions(ctx context.Context, c config.Loader, store storage.Store, opts RunOptions) (result Result, err error) {
	started := time.Now()
	result.Configuration = Configuration{
		Workers:           c.Workers,
		BlockRows:         c.BlockRows,
		BatchRows:         c.BatchRows,
		GOMAXPROCS:        runtime.GOMAXPROCS(0),
		Storage:           c.Storage,
		Format:            c.Format,
		WindowMinutes:     c.WindowMinutes,
		ProcessingVersion: ProcessingVersion,
	}
	if err := c.Validate(); err != nil {
		return result, err
	}
	inputs := c.InputFiles()
	sources, err := inputChecksums(inputs)
	if err != nil {
		return result, err
	}
	sourceHash := combinedSourceChecksum(sources)
	catalogHash, err := FileSHA256(c.ZoneCatalog)
	if err != nil {
		return result, err
	}
	if c.ZoneSHA256File != "" {
		b, e := os.ReadFile(c.ZoneSHA256File)
		if e != nil {
			return result, e
		}
		if strings.TrimSpace(string(b)) != catalogHash {
			return result, fmt.Errorf("zone catalog checksum mismatch")
		}
	}
	zones, err := ReadZones(c.ZoneCatalog)
	if err != nil {
		return result, err
	}
	start, end, loc, err := c.Period()
	if err != nil {
		return result, err
	}
	windows := int64(end.Sub(start)/(time.Duration(c.WindowMinutes)*time.Minute)) * int64(len(zones))
	if windows > int64(c.WindowLimit()) {
		return result, fmt.Errorf("snapshot needs %d windows, exceeding max_windows %d", windows, c.WindowLimit())
	}
	identity := fmt.Sprintf("%s|%s|%s|%s|%s|%d|%s|%s", sourceHash, catalogHash, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), c.Timezone, c.WindowMinutes, c.Format, ProcessingVersion)
	h := sha256.Sum256([]byte(identity))
	datasetID := "ds-" + hex.EncodeToString(h[:16])
	existing, err := store.FindComplete(ctx, datasetID)
	if err != nil {
		return result, err
	}
	if existing != nil {
		if opts.RejectReuse {
			return result, fmt.Errorf("%w: dataset %s load %s", ErrReuseRejected, existing.ID, existing.LoadID)
		}
		checksum, e := FileSHA256(filepath.FromSlash(existing.Snapshot.Path))
		if e != nil {
			return result, fmt.Errorf("published snapshot unavailable: %w", e)
		}
		if checksum != existing.Snapshot.SHA256 {
			return result, fmt.Errorf("published snapshot checksum mismatch")
		}
		if err := store.Complete(ctx, *existing); err != nil {
			return result, err
		}
		result.Manifest = *existing
		result.Reused = true
		result.Timings.TotalSeconds = time.Since(started).Seconds()
		return result, nil
	}
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return result, err
	}
	m := domain.Manifest{ID: datasetID, Name: c.Name, LoadID: hex.EncodeToString(token[:]), Status: "loading", Source: c.Source, SourceURL: c.SourceURL, SourceSHA256: sourceHash, CatalogSHA256: catalogHash, Format: c.Format, Timezone: c.Timezone, Start: start.UTC(), End: end.UTC(), WindowMinutes: c.WindowMinutes, ProcessingVersion: ProcessingVersion, CreatedAt: time.Now().UTC(), Zones: zones, Stats: domain.Stats{Rejections: map[string]int64{}}}
	if len(inputs) > 1 {
		m.Sources = sources
	}
	if err := store.Begin(ctx, m); err != nil {
		return result, err
	}
	defer func() {
		if err != nil {
			m.Status = "failed"
			m.Error = err.Error()
			failedCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if e := store.Fail(failedCtx, m); e != nil {
				err = fmt.Errorf("%w; failed to record load failure: %v", err, e)
			}
			result.Manifest = m
		}
	}()
	zoneSet := map[int]bool{}
	for _, z := range zones {
		zoneSet[z.ID] = true
	}
	preparationEnd := time.Now()
	computeStart := preparationEnd
	counts := map[features.Key]int64{}
	m.Stats, err = process(ctx, inputs, c, loc, start, end, zoneSet, m.ID, m.LoadID, store, counts)
	if err != nil {
		return result, err
	}
	if m.Stats.Accepted == 0 {
		return result, fmt.Errorf("no valid trips in selected period")
	}
	// Do not publish a checksum for a source that changed during ingestion.
	for i, input := range inputs {
		after, err := FileSHA256(input.Path)
		if err != nil {
			return result, err
		}
		if after != sources[i].SHA256 {
			return result, fmt.Errorf("source changed during ingestion: %s", input.Path)
		}
	}
	computeEnd := time.Now()
	publicationStart := computeEnd
	dir := filepath.Join(c.Output, m.ID, m.LoadID)
	m.Snapshot, err = features.Export(ctx, m, counts, dir, c.BatchRows, store.WriteWindows)
	if err != nil {
		return result, err
	}
	m.Stats.ElapsedSeconds = time.Since(started).Seconds()
	if m.Stats.ElapsedSeconds > 0 {
		m.Stats.RowsPerSecond = float64(m.Stats.Read) / m.Stats.ElapsedSeconds
		m.Stats.AcceptedPerSecond = float64(m.Stats.Accepted) / m.Stats.ElapsedSeconds
	}
	m.Status = "complete"
	m.CompletedAt = time.Now().UTC()
	if err := store.Complete(ctx, m); err != nil {
		return result, err
	}
	totalEnd := time.Now()
	result.Manifest = m
	result.Timings = Timings{
		PreparationSeconds: seconds(preparationEnd.Sub(started)),
		ComputeSeconds:     seconds(computeEnd.Sub(computeStart)),
		EvaluationSeconds:  nil,
		PublicationSeconds: seconds(totalEnd.Sub(publicationStart)),
		TotalSeconds:       totalEnd.Sub(started).Seconds(),
	}
	return result, nil
}

type blockResult struct {
	trips []domain.Trip
	stats domain.Stats
}

func process(parent context.Context, inputs []config.InputFile, c config.Loader, loc *time.Location, start, end time.Time, zones map[int]bool, datasetID, loadID string, store storage.Store, counts map[features.Key]int64) (domain.Stats, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	jobs := make(chan []domain.RawTrip, c.Workers*2)
	results := make(chan blockResult, c.Workers*2)
	sourceErr := make(chan error, 1)
	go func() {
		defer close(jobs)
		sourceErr <- readInputs(ctx, inputs, c.Format, c.BlockRows, func(rows []domain.RawTrip) error {
			select {
			case jobs <- rows:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var wg sync.WaitGroup
	for i := 0; i < c.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for rows := range jobs {
				if ctx.Err() != nil {
					return
				}
				b := blockResult{trips: make([]domain.Trip, 0, len(rows)), stats: domain.Stats{Read: int64(len(rows)), Rejections: map[string]int64{}}}
				for _, r := range rows {
					t, reason := validate(r, loc, start, end, zones, datasetID, loadID)
					switch reason {
					case "":
						b.trips = append(b.trips, t)
						b.stats.Accepted++
					case "outside_period":
						b.stats.OutsidePeriod++
					default:
						b.stats.Rejected++
						b.stats.Rejections[reason]++
					}
				}
				select {
				case results <- b:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() { wg.Wait(); close(results) }()
	stats := domain.Stats{Rejections: map[string]int64{}}
	batch := make([]domain.Trip, 0, c.BatchRows)
	var failure error
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := store.WriteTrips(ctx, batch); err != nil {
			return err
		}
		stats.Persisted += int64(len(batch))
		batch = make([]domain.Trip, 0, c.BatchRows)
		return nil
	}
	windowSeconds := int64(c.WindowMinutes * 60)
	for b := range results {
		if failure != nil {
			continue
		}
		stats.Read += b.stats.Read
		stats.Accepted += b.stats.Accepted
		stats.Rejected += b.stats.Rejected
		stats.OutsidePeriod += b.stats.OutsidePeriod
		for k, v := range b.stats.Rejections {
			stats.Rejections[k] += v
		}
		for _, t := range b.trips {
			key := features.Key{Zone: t.PickupZone, Unix: t.Pickup.Unix() / windowSeconds * windowSeconds}
			counts[key]++
			batch = append(batch, t)
			if len(batch) == c.BatchRows {
				if e := flush(); e != nil {
					failure = e
					cancel()
					break
				}
			}
		}
	}
	readErr := <-sourceErr
	if failure != nil {
		return stats, failure
	}
	if readErr != nil {
		return stats, readErr
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	if err := flush(); err != nil {
		return stats, err
	}
	if stats.Read != stats.Accepted+stats.Rejected+stats.OutsidePeriod || stats.Accepted != stats.Persisted {
		return stats, fmt.Errorf("row accounting invariant failed")
	}
	return stats, nil
}
