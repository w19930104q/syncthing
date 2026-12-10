// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/syncthing/syncthing/internal/db/sqlite"
	"github.com/syncthing/syncthing/lib/dailystats"
	modelmocks "github.com/syncthing/syncthing/lib/model/mocks"
)

func TestGetDailyStatsHandler(t *testing.T) {
	ctx := context.Background()
	sdb, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })

	loc := time.Local
	today := dailystats.BeginningOfDay(time.Now(), loc)
	yesterday := today.AddDate(0, 0, -1)

	store := dailystats.New(sdb, dailystats.WithLocation(loc))
	if err := store.RecordFile(ctx, today, "default", "DEVICE-ONE", 100); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(ctx, today, "default", "DEVICE-ONE", 2, 200); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordFile(ctx, yesterday, "photos", "DEVICE-TWO", 50); err != nil {
		t.Fatal(err)
	}

	m := new(modelmocks.Model)
	m.DailyStatsReturns(store)
	s := &service{model: m}

	url := "/rest/stats/daily?start=" + yesterday.Format(dailystats.DateLayout) +
		"&end=" + today.Format(dailystats.DateLayout)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	rec := httptest.NewRecorder()
	s.getDailyStats(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("unexpected content type %q", ct)
	}

	var resp dailyStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Start != yesterday.Format(dailystats.DateLayout) || resp.End != today.Format(dailystats.DateLayout) {
		t.Errorf("bad window: %q..%q", resp.Start, resp.End)
	}
	if len(resp.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d: %+v", len(resp.Rows), resp.Rows)
	}

	// Today's default/DEVICE-ONE bucket accumulated both records.
	var todayRow *dailystats.Row
	for i := range resp.Rows {
		if resp.Rows[i].Date == today.Format(dailystats.DateLayout) &&
			resp.Rows[i].Folder == "default" && resp.Rows[i].Device == "DEVICE-ONE" {
			todayRow = &resp.Rows[i]
		}
	}
	if todayRow == nil {
		t.Fatalf("missing accumulated today row: %+v", resp.Rows)
	}
	if todayRow.Files != 3 || todayRow.Bytes != 300 {
		t.Errorf("accumulated bucket wrong: %+v", todayRow)
	}
	if resp.Totals.Files != 4 || resp.Totals.Bytes != 350 {
		t.Errorf("bad totals: %+v", resp.Totals)
	}
	if len(resp.Days) != 2 || len(resp.Folders) != 2 {
		t.Errorf("bad aggregations: days=%d folders=%d", len(resp.Days), len(resp.Folders))
	}

	// Folder filter is passed through.
	req = httptest.NewRequest(http.MethodGet, "/rest/stats/daily?folder=photos&days=7", nil)
	rec = httptest.NewRecorder()
	s.getDailyStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("folder filter: expected 200, got %d", rec.Code)
	}
	var filtered dailyStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Rows) != 1 || filtered.Rows[0].Folder != "photos" {
		t.Fatalf("folder filter not applied: %+v", filtered.Rows)
	}

	// Bad date yields 400.
	req = httptest.NewRequest(http.MethodGet, "/rest/stats/daily?start=bad", nil)
	rec = httptest.NewRecorder()
	s.getDailyStats(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad date, got %d", rec.Code)
	}

	// A model without a stats store (test double) returns an empty payload
	// instead of panicking.
	emptyMock := new(modelmocks.Model)
	sEmpty := &service{model: emptyMock}
	req = httptest.NewRequest(http.MethodGet, "/rest/stats/daily", nil)
	rec = httptest.NewRecorder()
	sEmpty.getDailyStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("nil store: expected 200, got %d", rec.Code)
	}
	var empty dailyStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatal(err)
	}
	if len(empty.Rows) != 0 || len(empty.Days) != 0 || len(empty.Folders) != 0 {
		t.Fatalf("expected empty payload, got %+v", empty)
	}
}
