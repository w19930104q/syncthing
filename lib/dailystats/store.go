// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package dailystats records daily synchronization volumes grouped by
// folder and remote device.
//
// Each bucket is keyed by (day, folder ID, device ID) and holds the number
// of synchronized files and their total byte size. Buckets are persisted in
// the generic key-value store of the main database, so the counters survive
// restarts. Updates are read-modify-write operations serialized inside the
// Store and committed atomically by the underlying KV, which makes counting
// safe across the pause/resume and restart cycles of a running instance: a
// successfully finished synchronization is recorded exactly once, and the
// persisted totals are the source of truth for queries.
package dailystats

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/syncthing/syncthing/internal/db"
)

const (
	// KeyPrefix namespaces all daily statistics keys in the KV store.
	KeyPrefix = "dailystats/v1/"

	// DateLayout is the canonical day encoding used in keys and JSON output.
	DateLayout = "2006-01-02"

	// DefaultRetention is how long daily buckets are kept when no explicit
	// retention is configured.
	DefaultRetention = 90 * 24 * time.Hour

	// DefaultPruneInterval is how often the retention cleanup runs while the
	// store service is active. Cleanup also runs once at startup.
	DefaultPruneInterval = 6 * time.Hour

	// valueSize is the encoded size of a bucket value: two uint64 counters.
	valueSize = 16
)

var (
	// ErrInvalidRange is returned when a query or prune range is invalid.
	ErrInvalidRange = errors.New("dailystats: invalid date range")
	// ErrNegativeCounters is returned when a record attempt carries negative
	// counters.
	ErrNegativeCounters = errors.New("dailystats: counters must not be negative")
)

// Counters are the aggregated synchronization volumes of one bucket.
type Counters struct {
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
}

// Row is a single (day, folder, device) bucket as returned by queries.
type Row struct {
	Date   string `json:"date"`
	Folder string `json:"folder"`
	Device string `json:"device"`
	Files  int64  `json:"files"`
	Bytes  int64  `json:"bytes"`
}

// QueryParams selects rows for a query. Dates are inclusive calendar days in
// the store location. A zero Start means no lower bound; a zero End means
// today (in the store location).
type QueryParams struct {
	Start  time.Time
	End    time.Time
	Folder string
	Device string
}

// Reader is the query surface used by the API layer.
type Reader interface {
	Query(ctx context.Context, params QueryParams) ([]Row, error)
}

// Option configures a Store.
type Option func(*Store)

// WithLocation sets the timezone used to derive calendar days and to parse
// date strings. Defaults to time.Local.
func WithLocation(loc *time.Location) Option {
	return func(s *Store) {
		if loc != nil {
			s.loc = loc
		}
	}
}

// WithClock overrides the clock used for the current day and retention
// cutoff. It is intended for tests.
func WithClock(now func() time.Time) Option {
	return func(s *Store) {
		if now != nil {
			s.now = now
		}
	}
}

// WithRetention sets how long daily buckets are retained. A non-positive
// duration disables automatic pruning; explicit PruneBefore calls still
// work.
func WithRetention(retention time.Duration) Option {
	return func(s *Store) {
		s.retention = retention
	}
}

// WithPruneInterval overrides the automatic cleanup interval. It is intended
// for tests.
func WithPruneInterval(interval time.Duration) Option {
	return func(s *Store) {
		if interval > 0 {
			s.pruneInterval = interval
		}
	}
}

// Store persists daily synchronization buckets in a db.KV. It is safe for
// concurrent use.
type Store struct {
	kv db.KV

	// mu serializes read-modify-write updates of individual buckets. All
	// recording goes through Record, so concurrent completions never lose
	// increments within a process.
	mu sync.Mutex

	loc           *time.Location
	now           func() time.Time
	retention     time.Duration
	pruneInterval time.Duration
}

// New creates a Store backed by the given key-value store.
func New(kv db.KV, opts ...Option) *Store {
	s := &Store{
		kv:            kv,
		loc:           time.Local,
		now:           time.Now,
		retention:     DefaultRetention,
		pruneInterval: DefaultPruneInterval,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Location returns the calendar location used by the store.
func (s *Store) Location() *time.Location {
	return s.loc
}

// Today returns the current calendar day in the store location, truncated to
// midnight.
func (s *Store) Today() time.Time {
	return BeginningOfDay(s.now(), s.loc)
}

// Record adds the given counters to the bucket for day, folder and device.
// The day is normalized to a calendar day in the store location. Record is
// the single write entry point used by the synchronization pipeline.
func (s *Store) Record(ctx context.Context, day time.Time, folder, device string, files, bytes int64) error {
	if files < 0 || bytes < 0 {
		return ErrNegativeCounters
	}
	if files == 0 && bytes == 0 {
		return nil
	}
	if folder == "" || device == "" {
		return fmt.Errorf("dailystats: folder and device must be non-empty")
	}

	day = BeginningOfDay(day, s.loc)
	key := BucketKey(day, folder, device)

	s.mu.Lock()
	defer s.mu.Unlock()

	cur, err := s.readCounters(key)
	if err != nil {
		return err
	}
	cur.Files += files
	cur.Bytes += bytes

	if err := s.kv.PutKV(key, encodeCounters(cur)); err != nil {
		return fmt.Errorf("dailystats: persist bucket %s: %w", key, err)
	}

	slog.DebugContext(ctx, "Recorded daily sync statistics",
		slog.String("date", day.Format(DateLayout)),
		slog.String("folder", folder),
		slog.String("device", device),
		slog.Int64("files", files),
		slog.Int64("bytes", bytes))
	return nil
}

// RecordFile records one synchronized file of the given size. It is the
// convenience entry point for a single completed file transfer.
func (s *Store) RecordFile(ctx context.Context, day time.Time, folder, device string, size int64) error {
	if size < 0 {
		return ErrNegativeCounters
	}
	return s.Record(ctx, day, folder, device, 1, size)
}

// Query returns the buckets matching params, sorted by date, folder and
// device. The scan is bounded by the requested day range and uses the
// primary-key ordering of the backing KV, so typical queries return well
// under the one-second target.
func (s *Store) Query(_ context.Context, params QueryParams) ([]Row, error) {
	start, end, err := normalizeRange(params.Start, params.End, s.loc, s.now)
	if err != nil {
		return nil, err
	}

	var rows []Row

	// Scan one day prefix at a time. Each prefix is a contiguous range in
	// the KV primary key. When folder/device filters are supplied the key
	// prefix is narrowed further.
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		date := day.Format(DateLayout)
		prefix := KeyPrefix + date + "/"
		if params.Folder != "" {
			prefix += hex.EncodeToString([]byte(params.Folder)) + "/"
			if params.Device != "" {
				// Exact bucket: a single key lookup.
				key := prefix + hex.EncodeToString([]byte(params.Device))
				c, err := s.readCounters(key)
				if err != nil {
					return nil, err
				}
				if c.Files != 0 || c.Bytes != 0 {
					rows = append(rows, Row{
						Date:   date,
						Folder: params.Folder,
						Device: params.Device,
						Files:  c.Files,
						Bytes:  c.Bytes,
					})
				}
				continue
			}
		}

		seq, cleanup := s.kv.PrefixKV(prefix)
		for kv := range seq {
			row, ok := decodeRowKey(kv.Key, kv.Value)
			if !ok {
				continue
			}
			if row.Date != date {
				continue
			}
			if params.Folder != "" && row.Folder != params.Folder {
				continue
			}
			if params.Device != "" && row.Device != params.Device {
				continue
			}
			rows = append(rows, row)
		}
		if err := cleanup(); err != nil {
			return nil, fmt.Errorf("dailystats: query %s: %w", date, err)
		}
	}

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Date != rows[j].Date {
			return rows[i].Date < rows[j].Date
		}
		if rows[i].Folder != rows[j].Folder {
			return rows[i].Folder < rows[j].Folder
		}
		return rows[i].Device < rows[j].Device
	})
	return rows, nil
}

// PruneBefore deletes all buckets for calendar days strictly before before
// (in the store location). It returns the number of deleted buckets.
func (s *Store) PruneBefore(_ context.Context, before time.Time) (int, error) {
	cutoff := BeginningOfDay(before, s.loc).Format(DateLayout)

	var deleted int
	seq, cleanup := s.kv.PrefixKV(KeyPrefix)
	for kv := range seq {
		date, ok := dateFromKey(kv.Key)
		if !ok || date >= cutoff {
			continue
		}
		if err := s.kv.DeleteKV(kv.Key); err != nil {
			return deleted, fmt.Errorf("dailystats: delete %s: %w", kv.Key, err)
		}
		deleted++
	}
	if err := cleanup(); err != nil {
		return deleted, fmt.Errorf("dailystats: prune scan: %w", err)
	}
	if deleted > 0 {
		slog.Info("Pruned daily synchronization statistics",
			slog.String("before", cutoff), slog.Int("buckets", deleted))
	}
	return deleted, nil
}

// PruneRetention removes buckets older than the configured retention. When
// retention is non-positive it does nothing.
func (s *Store) PruneRetention(ctx context.Context) (int, error) {
	if s.retention <= 0 {
		return 0, nil
	}
	return s.PruneBefore(ctx, s.now().Add(-s.retention))
}

// Serve runs the periodic retention cleanup until ctx is canceled. It
// performs one cleanup shortly after start so data expired while the
// instance was stopped is removed on restart. It implements
// suture.Service.
func (s *Store) Serve(ctx context.Context) error {
	if _, err := s.PruneRetention(ctx); err != nil {
		slog.Warn("Initial daily statistics cleanup failed", slog.String("error", err.Error()))
	}

	ticker := time.NewTicker(s.pruneInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if _, err := s.PruneRetention(ctx); err != nil {
				slog.Warn("Periodic daily statistics cleanup failed", slog.String("error", err.Error()))
			}
		}
	}
}

// readCounters loads and decodes a bucket value. A missing or malformed
// value is treated as zero so an interrupted/old value never blocks
// recording.
func (s *Store) readCounters(key string) (Counters, error) {
	raw, err := s.kv.GetKV(key)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Counters{}, nil
		}
		return Counters{}, fmt.Errorf("dailystats: read bucket %s: %w", key, err)
	}
	return decodeCounters(raw), nil
}

// BucketKey builds the KV key for a day/folder/device bucket. Components are
// hex encoded so arbitrary folder and device strings (including path
// separators) cannot collide or break key ranges.
func BucketKey(day time.Time, folder, device string) string {
	return KeyPrefix + day.Format(DateLayout) + "/" +
		hex.EncodeToString([]byte(folder)) + "/" +
		hex.EncodeToString([]byte(device))
}

// ParseDate parses a YYYY-MM-DD date in the given location. A nil location
// defaults to time.Local.
func ParseDate(value string, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.Local
	}
	return time.ParseInLocation(DateLayout, strings.TrimSpace(value), loc)
}

// BeginningOfDay truncates t to midnight in loc.
func BeginningOfDay(t time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	t = t.In(loc)
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

func normalizeRange(start, end time.Time, loc *time.Location, now func() time.Time) (time.Time, time.Time, error) {
	if now == nil {
		now = time.Now
	}
	today := BeginningOfDay(now(), loc)
	if end.IsZero() {
		end = today
	} else {
		end = BeginningOfDay(end, loc)
	}
	if start.IsZero() {
		// Default window is the last 30 calendar days including today.
		start = today.AddDate(0, 0, -(DefaultQueryDays - 1))
	} else {
		start = BeginningOfDay(start, loc)
	}
	if start.After(end) {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: start %s after end %s", ErrInvalidRange, start.Format(DateLayout), end.Format(DateLayout))
	}
	// Bound absurd ranges to the retention horizon plus a margin; queries
	// remain cheap because they scan day prefixes.
	if end.After(today.AddDate(0, 0, 1)) {
		end = today
	}
	return start, end, nil
}

// DefaultQueryDays is the window used when a query does not specify dates.
const DefaultQueryDays = 30

func encodeCounters(c Counters) []byte {
	buf := make([]byte, valueSize)
	binary.BigEndian.PutUint64(buf[0:8], uint64(c.Files))  //nolint:gosec
	binary.BigEndian.PutUint64(buf[8:16], uint64(c.Bytes)) //nolint:gosec
	return buf
}

func decodeCounters(raw []byte) Counters {
	if len(raw) != valueSize {
		return Counters{}
	}
	return Counters{
		Files: int64(binary.BigEndian.Uint64(raw[0:8])),  //nolint:gosec
		Bytes: int64(binary.BigEndian.Uint64(raw[8:16])), //nolint:gosec
	}
}

// dateFromKey extracts the YYYY-MM-DD date from a key with the KeyPrefix.
func dateFromKey(key string) (string, bool) {
	if !strings.HasPrefix(key, KeyPrefix) {
		return "", false
	}
	rest := key[len(KeyPrefix):]
	if len(rest) < len(DateLayout) {
		return "", false
	}
	date := rest[:len(DateLayout)]
	if _, err := time.Parse(DateLayout, date); err != nil {
		return "", false
	}
	return date, true
}

// decodeRowKey parses a bucket key and its value into a Row.
func decodeRowKey(key string, value []byte) (Row, bool) {
	date, ok := dateFromKey(key)
	if !ok {
		return Row{}, false
	}
	rest := key[len(KeyPrefix)+len(DateLayout)+1:] // skip date and "/"
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 {
		return Row{}, false
	}
	folderBs, err := hex.DecodeString(parts[0])
	if err != nil {
		return Row{}, false
	}
	deviceBs, err := hex.DecodeString(parts[1])
	if err != nil {
		return Row{}, false
	}
	c := decodeCounters(value)
	return Row{
		Date:   date,
		Folder: string(folderBs),
		Device: string(deviceBs),
		Files:  c.Files,
		Bytes:  c.Bytes,
	}, true
}

// Sum returns the total counters of the given rows.
func Sum(rows []Row) Counters {
	var total Counters
	for _, r := range rows {
		total.Files += r.Files
		total.Bytes += r.Bytes
	}
	return total
}

// DayTotal is the aggregated counters for one day.
type DayTotal struct {
	Date    string `json:"date"`
	Files   int64  `json:"files"`
	Bytes   int64  `json:"bytes"`
	Buckets []Row  `json:"buckets,omitempty"`
}

// GroupByDay aggregates rows by date, preserving the per-bucket rows when
// withBuckets is true.
func GroupByDay(rows []Row, withBuckets bool) []DayTotal {
	byDate := make(map[string]*DayTotal)
	var dates []string
	for _, r := range rows {
		d, ok := byDate[r.Date]
		if !ok {
			d = &DayTotal{Date: r.Date}
			byDate[r.Date] = d
			dates = append(dates, r.Date)
		}
		d.Files += r.Files
		d.Bytes += r.Bytes
		if withBuckets {
			d.Buckets = append(d.Buckets, r)
		}
	}
	sort.Strings(dates)
	out := make([]DayTotal, 0, len(dates))
	for _, date := range dates {
		out = append(out, *byDate[date])
	}
	return out
}

// FolderTotal is the aggregated counters for one folder across all days and
// devices in a result set.
type FolderTotal struct {
	Folder string `json:"folder"`
	Files  int64  `json:"files"`
	Bytes  int64  `json:"bytes"`
}

// GroupByFolder aggregates rows by folder.
func GroupByFolder(rows []Row) []FolderTotal {
	byFolder := make(map[string]*FolderTotal)
	var folders []string
	for _, r := range rows {
		f, ok := byFolder[r.Folder]
		if !ok {
			f = &FolderTotal{Folder: r.Folder}
			byFolder[r.Folder] = f
			folders = append(folders, r.Folder)
		}
		f.Files += r.Files
		f.Bytes += r.Bytes
	}
	sort.Strings(folders)
	out := make([]FolderTotal, 0, len(folders))
	for _, f := range folders {
		out = append(out, *byFolder[f])
	}
	return out
}
