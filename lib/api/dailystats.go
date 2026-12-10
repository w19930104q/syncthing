// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/syncthing/syncthing/lib/dailystats"
)

// dailyStatsResponse is the payload of GET /rest/stats/daily. Rows are the
// raw (day, folder, device) buckets; Days and Folders are convenient
// aggregations for the UI.
type dailyStatsResponse struct {
	Start   string                   `json:"start"`
	End     string                   `json:"end"`
	Rows    []dailystats.Row         `json:"rows"`
	Days    []dailystats.DayTotal    `json:"days"`
	Folders []dailystats.FolderTotal `json:"folders"`
	Totals  dailystats.Counters      `json:"totals"`
}

// getDailyStats serves the per-day, per-folder, per-device synchronization
// statistics.
//
// Query parameters:
//
//	start, end  inclusive calendar dates as YYYY-MM-DD (local time). Either
//	            may be omitted; the default window is the last 30 days.
//	from, to    aliases for start and end.
//	days        number of days ending today to return (overrides start when
//	            start is not given).
//	folder      optional exact folder ID filter.
//	device      optional exact device ID filter.
func (s *service) getDailyStats(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	loc := time.Local

	today := dailystats.BeginningOfDay(time.Now(), loc)
	start := time.Time{}
	end := time.Time{}

	startStr := firstNonEmpty(qs.Get("start"), qs.Get("from"))
	endStr := firstNonEmpty(qs.Get("end"), qs.Get("to"))

	if startStr != "" {
		d, err := dailystats.ParseDate(startStr, loc)
		if err != nil {
			http.Error(w, "Invalid start date; expected YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		start = d
	}
	if endStr != "" {
		d, err := dailystats.ParseDate(endStr, loc)
		if err != nil {
			http.Error(w, "Invalid end date; expected YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		end = d
	}

	if daysStr := qs.Get("days"); daysStr != "" && start.IsZero() {
		days, err := strconv.Atoi(daysStr)
		if err != nil || days <= 0 {
			http.Error(w, "Invalid days parameter; expected a positive integer", http.StatusBadRequest)
			return
		}
		if days > 3650 {
			days = 3650
		}
		start = today.AddDate(0, 0, -(days - 1))
		if end.IsZero() {
			end = today
		}
	}

	reader := s.model.DailyStats()
	if reader == nil {
		// The model is a test double without a statistics store.
		sendJSON(w, dailyStatsResponse{
			Start:   effectiveDate(start, today),
			End:     effectiveDate(end, today),
			Rows:    []dailystats.Row{},
			Days:    []dailystats.DayTotal{},
			Folders: []dailystats.FolderTotal{},
		})
		return
	}

	rows, err := reader.Query(r.Context(), dailystats.QueryParams{
		Start:  start,
		End:    end,
		Folder: qs.Get("folder"),
		Device: qs.Get("device"),
	})
	if err != nil {
		if errors.Is(err, dailystats.ErrInvalidRange) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	if rows == nil {
		rows = []dailystats.Row{}
	}

	// Report the actual queried window bounds. Query normalizes defaults,
	// so mirror that for the response.
	respStart := start
	if respStart.IsZero() {
		respStart = today.AddDate(0, 0, -(dailystats.DefaultQueryDays - 1))
	}
	respEnd := end
	if respEnd.IsZero() {
		respEnd = today
	}

	sendJSON(w, dailyStatsResponse{
		Start:   respStart.Format(dailystats.DateLayout),
		End:     respEnd.Format(dailystats.DateLayout),
		Rows:    rows,
		Days:    dailystats.GroupByDay(rows, true),
		Folders: dailystats.GroupByFolder(rows),
		Totals:  dailystats.Sum(rows),
	})
}

func effectiveDate(t, fallback time.Time) string {
	if t.IsZero() {
		return fallback.Format(dailystats.DateLayout)
	}
	return t.Format(dailystats.DateLayout)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
