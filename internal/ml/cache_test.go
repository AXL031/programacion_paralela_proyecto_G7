package ml

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/proyecto-g7/transporte/internal/domain"
	"github.com/proyecto-g7/transporte/internal/features"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestReadTrainingRowsMatchesPreparedDataset(t *testing.T) {
	raw := rawRows()
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var content bytes.Buffer
	writer := json.NewEncoder(&content)
	for i := range raw {
		raw[i].Origin = start.Add(time.Duration(i) * 15 * time.Minute)
		raw[i].TargetStart = raw[i].Origin
		if err := writer.Encode(raw[i]); err != nil {
			t.Fatal(err)
		}
	}
	encoder, err := Fit(raw)
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := Prepare(raw, encoder)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content.Bytes())
	snapshot := domain.Snapshot{SHA256: hex.EncodeToString(sum[:]), Examples: int64(len(raw)), Splits: map[string]int64{"train": int64(len(dataset.Train))}}
	path := filepath.Join(t.TempDir(), "snapshot.ndjson")
	if err := os.WriteFile(path, content.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadTrainingRows(context.Background(), path, snapshot, encoder)
	if err != nil || !reflect.DeepEqual(rows, dataset.Train) {
		t.Fatalf("streamed training rows differ from prepared dataset: %v", err)
	}
	// A valid change to the test split must still invalidate the worker's checksum.
	last := raw[len(raw)-1]
	last.Target++
	content.Truncate(bytes.LastIndexByte(content.Bytes()[:content.Len()-1], '\n') + 1)
	if err := writer.Encode(last); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTrainingRows(context.Background(), path, snapshot, encoder); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected rejection of modified test row, got %v", err)
	}
}

func TestSnapshotCacheRejectsChangedBytes(t *testing.T) {
	origin := time.Date(2024, 1, 1, 5, 15, 0, 0, time.UTC)
	row := features.Example{ZoneID: 161, Origin: origin, TargetStart: origin, HourCos: 1, Lag1: 7, Target: 8, Split: "train"}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "snapshot.ndjson")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	checksum := hex.EncodeToString(sum[:])
	for i := 0; i < 2; i++ {
		rows, err := LoadSnapshot(context.Background(), path, checksum)
		if err != nil || len(rows) != 1 || rows[0].Target != 8 {
			t.Fatalf("load: %v, %v", rows, err)
		}
	}
	// The cached row must never hide a later modification of the underlying file.
	row.Target = 9
	raw, _ = json.Marshal(row)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(context.Background(), path, checksum); err == nil {
		t.Fatal("cache accepted modified snapshot")
	}
}
