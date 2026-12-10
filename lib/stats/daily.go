// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package stats

import (
	"time"

	"github.com/syncthing/syncthing/internal/db"
	"github.com/syncthing/syncthing/lib/dailystats"
)

// The daily synchronization statistics implementation lives in
// lib/dailystats. These aliases and constructor keep it reachable from the
// same stats package that hosts the per-device and per-folder statistics
// references backing /rest/stats/device and /rest/stats/folder.

// DailyStatsStore persists and queries daily per-folder/per-device buckets.
type DailyStatsStore = dailystats.Store

// DailyStatsRow is one (day, folder, device) bucket.
type DailyStatsRow = dailystats.Row

// DailyStatsQuery selects rows for a query.
type DailyStatsQuery = dailystats.QueryParams

// DailyStatsCounters are the file and byte counters of a bucket.
type DailyStatsCounters = dailystats.Counters

// DefaultDailyStatsRetention is the default retention horizon for daily
// statistics.
const DefaultDailyStatsRetention = dailystats.DefaultRetention

// NewDailyStatsReference creates a daily statistics store backed by the
// given key-value store (typically the main database).
func NewDailyStatsReference(kv db.KV, opts ...dailystats.Option) *dailystats.Store {
	return dailystats.New(kv, opts...)
}

// DailyStatsRetentionFromDays converts a configured retention in days to a
// duration. A non-positive value yields zero, which selects the store
// default behavior.
func DailyStatsRetentionFromDays(days int) time.Duration {
	if days <= 0 {
		return 0
	}
	return time.Duration(days) * 24 * time.Hour
}
