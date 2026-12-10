// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package dailystats_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/syncthing/syncthing/internal/db"
	"github.com/syncthing/syncthing/internal/db/sqlite"
	"github.com/syncthing/syncthing/lib/dailystats"
)

// fixedLocation is a deterministic timezone (UTC+8, like the task environment)
// so day boundaries in tests are stable.
var fixedLocation = time.FixedZone("CST", 8*60*60)

func newTestStore(t *testing.T) (*dailystats.Store, *sqlite.DB) {
	t.Helper()
	sdb, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	clk := &fakeClock{now: time.Date(2026, 12, 11, 12, 0, 0, 0, fixedLocation)}
	s := dailystats.New(sdb,
		dailystats.WithLocation(fixedLocation),
		dailystats.WithClock(clk.Now),
		dailystats.WithRetention(30*24*time.Hour),
	)
	return s, sdb
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func day(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 9, 30, 0, 0, fixedLocation)
}

func TestRecordAndQueryGrouping(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)

	d1 := day(2026, 12, 9)
	d2 := day(2026, 12, 10)

	mustRecord := func(d time.Time, folder, device string, files, bytes int64) {
		t.Helper()
		if err := s.Record(ctx, d, folder, device, files, bytes); err != nil {
			t.Fatalf("Record(%s,%s,%s): %v", d.Format(dailystats.DateLayout), folder, device, err)
		}
	}

	mustRecord(d1, "default", "DEVICE-A", 2, 100)
	mustRecord(d1, "default", "DEVICE-A", 3, 300) // same bucket accumulates
	mustRecord(d1, "default", "DEVICE-B", 1, 50)
	mustRecord(d1, "photos", "DEVICE-A", 4, 4096)
	mustRecord(d2, "default", "DEVICE-A", 1, 250)
	mustRecord(d2, "photos", "DEVICE-B", 7, 7000)

	rows, err := s.Query(ctx, dailystats.QueryParams{Start: d1, End: d2})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatalf("expected 5 buckets, got %d: %+v", len(rows), rows)
	}

	got := map[string]dailystats.Row{}
	for _, r := range rows {
		got[r.Date+"|"+r.Folder+"|"+r.Device] = r
	}
	checks := []struct {
		key          string
		files, bytes int64
	}{
		{"2026-12-09|default|DEVICE-A", 5, 400},
		{"2026-12-09|default|DEVICE-B", 1, 50},
		{"2026-12-09|photos|DEVICE-A", 4, 4096},
		{"2026-12-10|default|DEVICE-A", 1, 250},
		{"2026-12-10|photos|DEVICE-B", 7, 7000},
	}
	for _, c := range checks {
		r, ok := got[c.key]
		if !ok {
			t.Errorf("missing bucket %s", c.key)
			continue
		}
		if r.Files != c.files || r.Bytes != c.bytes {
			t.Errorf("bucket %s = (%d files, %d bytes), want (%d, %d)", c.key, r.Files, r.Bytes, c.files, c.bytes)
		}
	}

	total := dailystats.Sum(rows)
	if total.Files != 18 || total.Bytes != 11796 {
		t.Errorf("unexpected total %+v", total)
	}

	// Date range filter.
	onlyD2, err := s.Query(ctx, dailystats.QueryParams{Start: d2, End: d2})
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyD2) != 2 {
		t.Fatalf("expected 2 rows for d2, got %d", len(onlyD2))
	}

	// Folder filter narrows to one folder across the range.
	photos, err := s.Query(ctx, dailystats.QueryParams{Start: d1, End: d2, Folder: "photos"})
	if err != nil {
		t.Fatal(err)
	}
	if len(photos) != 2 || photos[0].Folder != "photos" || photos[1].Folder != "photos" {
		t.Fatalf("bad folder filter result: %+v", photos)
	}

	// Exact folder+device lookup path.
	one, err := s.Query(ctx, dailystats.QueryParams{Start: d1, End: d1, Folder: "default", Device: "DEVICE-B"})
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].Files != 1 || one[0].Bytes != 50 {
		t.Fatalf("bad exact filter result: %+v", one)
	}

	// Aggregations.
	days := dailystats.GroupByDay(rows, false)
	if len(days) != 2 || days[0].Date != "2026-12-09" || days[0].Files != 10 || days[0].Bytes != 4546 {
		t.Errorf("bad day aggregation: %+v", days)
	}
	folders := dailystats.GroupByFolder(rows)
	if len(folders) != 2 || folders[0].Folder != "default" || folders[0].Files != 7 || folders[0].Bytes != 700 {
		t.Errorf("bad folder aggregation: %+v", folders)
	}
}

// TestPersistenceAcrossRestart verifies that buckets survive closing and
// reopening the database, which is the restart requirement. The sequence
// records before restart, reopens, records after restart, and asserts the
// exact cumulative totals (no loss and no duplication).
func TestPersistenceAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	open := func() (*dailystats.Store, *sqlite.DB) {
		t.Helper()
		sdb, err := sqlite.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s := dailystats.New(sdb, dailystats.WithLocation(fixedLocation))
		return s, sdb
	}

	d := day(2026, 12, 11)

	s1, db1 := open()
	if err := s1.RecordFile(ctx, d, "folder-a", "device-1", 100); err != nil {
		t.Fatal(err)
	}
	if err := s1.Record(ctx, d, "folder-a", "device-1", 2, 200); err != nil {
		t.Fatal(err)
	}
	if err := db1.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate restart: fresh store over the same database directory.
	s2, db2 := open()
	t.Cleanup(func() { _ = db2.Close() })

	rows, err := s2.Query(ctx, dailystats.QueryParams{Start: d, End: d})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected one persisted bucket after restart, got %+v", rows)
	}
	if rows[0].Files != 3 || rows[0].Bytes != 300 {
		t.Fatalf("persisted totals wrong: %+v", rows[0])
	}

	// More activity after the restart accumulates on top of persisted data.
	if err := s2.RecordFile(ctx, d, "folder-a", "device-1", 50); err != nil {
		t.Fatal(err)
	}
	rows, _ = s2.Query(ctx, dailystats.QueryParams{Start: d, End: d, Folder: "folder-a", Device: "device-1"})
	if len(rows) != 1 || rows[0].Files != 4 || rows[0].Bytes != 350 {
		t.Fatalf("post-restart accumulation wrong: %+v", rows)
	}
}

// TestPauseResumeDoesNotDuplicate models the pause/resume cycle at the
// statistics layer: recording stops while paused and resumes afterwards;
// each completed sync is recorded once, and retries of an already recorded
// completion are not replayed by the pipeline. Here we assert the store
// semantics that make this possible: independent Record calls add exactly
// their counters and reopening keeps the state.
func TestPauseResumeCycle(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	d := day(2026, 12, 11)

	// Before pause: two files synced.
	if err := s.RecordFile(ctx, d, "default", "peer", 10); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordFile(ctx, d, "default", "peer", 20); err != nil {
		t.Fatal(err)
	}

	// Paused: no completions are recorded (the model stops feeding).
	// Resume: one more file completes.
	if err := s.RecordFile(ctx, d, "default", "peer", 30); err != nil {
		t.Fatal(err)
	}

	rows, err := s.Query(ctx, dailystats.QueryParams{Start: d, End: d})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected single aggregated bucket, got %d", len(rows))
	}
	if rows[0].Files != 3 || rows[0].Bytes != 60 {
		t.Fatalf("pause/resume totals wrong: %+v", rows[0])
	}
}

func TestPruneRetention(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	clk := &fakeClock{now: time.Date(2026, 12, 11, 12, 0, 0, 0, fixedLocation)}
	// Rebuild store with the controllable clock and a 30-day retention.
	s = dailystats.New(mustKV(t),
		dailystats.WithLocation(fixedLocation),
		dailystats.WithClock(clk.Now),
		dailystats.WithRetention(30*24*time.Hour),
	)

	old := day(2026, 11, 1)         // 40 days before "now"
	cutoffEdge := day(2026, 11, 11) // exactly 30 days before Dec 11 -> kept (strictly older)
	recent := day(2026, 12, 10)

	if err := s.Record(ctx, old, "f", "d", 1, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(ctx, cutoffEdge, "f", "d", 1, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(ctx, recent, "f", "d", 1, 3); err != nil {
		t.Fatal(err)
	}

	deleted, err := s.PruneRetention(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("expected 1 pruned bucket, got %d", deleted)
	}

	rows, err := s.Query(ctx, dailystats.QueryParams{Start: day(2026, 11, 1), End: recent})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 remaining buckets, got %+v", rows)
	}

	// PruneBefore with an explicit cutoff removes the edge day too.
	deleted, err = s.PruneBefore(ctx, day(2026, 11, 12))
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("expected 1 more deletion, got %d", deleted)
	}
}

func TestInvalidRangeAndInputs(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)

	if _, err := s.Query(ctx, dailystats.QueryParams{
		Start: day(2026, 12, 12), End: day(2026, 12, 10),
	}); err == nil {
		t.Fatal("expected error for inverted range")
	}
	if err := s.Record(ctx, day(2026, 12, 11), "", "d", 1, 1); err == nil {
		t.Fatal("expected error for empty folder")
	}
	if err := s.Record(ctx, day(2026, 12, 11), "f", "", 1, 1); err == nil {
		t.Fatal("expected error for empty device")
	}
	if err := s.Record(ctx, day(2026, 12, 11), "f", "d", -1, 1); err == nil {
		t.Fatal("expected error for negative files")
	}
	if _, err := dailystats.ParseDate("2026-12-11", fixedLocation); err != nil {
		t.Fatal(err)
	}
	if _, err := dailystats.ParseDate("11/12/2026", fixedLocation); err == nil {
		t.Fatal("expected parse error for bad date")
	}
}

func TestConcurrentRecordsSameBucket(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	d := day(2026, 12, 11)

	const goroutines = 16
	const perG = 100
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perG; i++ {
				if err := s.RecordFile(ctx, d, "f", "d", 1); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	rows, err := s.Query(ctx, dailystats.QueryParams{Start: d, End: d, Folder: "f", Device: "d"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected one bucket, got %d", len(rows))
	}
	if want := int64(goroutines * perG); rows[0].Files != want || rows[0].Bytes != want {
		t.Fatalf("lost updates: got files=%d bytes=%d, want %d", rows[0].Files, rows[0].Bytes, want)
	}
}

// TestQueryLatency verifies the query path stays well under the one-second
// requirement with a realistic retention-sized dataset.
func TestQueryLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("latency test skipped in -short mode")
	}
	ctx := context.Background()
	sdb, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	s := dailystats.New(sdb, dailystats.WithLocation(fixedLocation))

	const days, folders, devices = 60, 10, 5
	base := day(2026, 10, 1)
	for di := 0; di < days; di++ {
		d := base.AddDate(0, 0, di)
		for fi := 0; fi < folders; fi++ {
			for dei := 0; dei < devices; dei++ {
				key := dailystats.BucketKey(d, fmt.Sprintf("folder-%02d", fi), fmt.Sprintf("device-%02d", dei))
				val := make([]byte, 16)
				// Populate directly to keep setup fast; values are nonzero.
				if err := sdb.PutKV(key, appendCounter(val, int64(di+1), int64(fi*1000+dei))); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	start := time.Now()
	rows, err := s.Query(ctx, dailystats.QueryParams{Start: base, End: base.AddDate(0, 0, days-1)})
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if len(rows) != days*folders*devices {
		t.Fatalf("expected %d rows, got %d", days*folders*devices, len(rows))
	}
	t.Logf("query of %d rows took %v", len(rows), elapsed)
	if elapsed > time.Second {
		t.Fatalf("query took %v, exceeds 1s budget", elapsed)
	}
}

func appendCounter(buf []byte, files, bytes int64) []byte {
	for i := 7; i >= 0; i-- {
		buf[i] = byte(files)
		files >>= 8
	}
	for i := 15; i >= 8; i-- {
		buf[i] = byte(bytes)
		bytes >>= 8
	}
	return buf
}

// mustKV returns a fresh KV for tests that build a second store over a new
// database (used by the prune test's clock injection).
func mustKV(t *testing.T) db.KV {
	t.Helper()
	sdb, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	return sdb
}

func TestServePrunesOnStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, _ := newTestStore(t)
	// The store from newTestStore uses a clock frozen at Dec 11 and 30-day
	// retention; record an old bucket and run the service briefly.
	if err := s.Record(ctx, day(2026, 1, 1), "f", "d", 1, 1); err != nil {
		t.Fatal(err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- s.Serve(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := s.Query(ctx, dailystats.QueryParams{Start: day(2026, 1, 1), End: day(2026, 12, 11)})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("old bucket was not pruned by Serve startup cleanup")
}
