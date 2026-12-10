// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package mocks

import (
	"github.com/syncthing/syncthing/lib/dailystats"
)

// DailyStats is the counterfeiter-style mock implementation for the
// model.Model.DailyStats method added by the daily statistics feature.
func (fake *Model) DailyStats() dailystats.Reader {
	fake.dailyStatsMutex.RLock()
	stub := fake.DailyStatsStub
	ret := fake.dailyStatsReturns.result1
	fake.dailyStatsMutex.RUnlock()

	fake.recordInvocation("DailyStats", nil)

	if stub != nil {
		return stub()
	}
	return ret
}

// DailyStatsReturns configures the value returned by DailyStats.
func (fake *Model) DailyStatsReturns(result1 dailystats.Reader) {
	fake.dailyStatsMutex.Lock()
	defer fake.dailyStatsMutex.Unlock()
	fake.dailyStatsReturns = struct {
		result1 dailystats.Reader
	}{result1: result1}
	fake.DailyStatsStub = nil
}

// DailyStatsCalls wires a stub function for DailyStats.
func (fake *Model) DailyStatsCalls(stub func() dailystats.Reader) {
	fake.dailyStatsMutex.Lock()
	defer fake.dailyStatsMutex.Unlock()
	fake.DailyStatsStub = stub
}
