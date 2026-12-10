// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package schedule

import (
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/config"
)

func testLocation() *time.Location {
	return time.FixedZone("CST", 8*60*60)
}

func workdaySchedule() config.FolderSchedule {
	return config.FolderSchedule{
		Enabled:  true,
		Timezone: "Asia/Shanghai",
		Windows: []config.ScheduleWindow{{
			Days:  config.ScheduleDays{config.ScheduleDayMonday, config.ScheduleDayTuesday, config.ScheduleDayWednesday, config.ScheduleDayThursday, config.ScheduleDayFriday},
			Start: "09:00",
			End:   "18:00",
		}},
	}
}

func TestWorkdayTransitionBoundaries(t *testing.T) {
	loc := testLocation()
	monday := time.Date(2024, 1, 1, 0, 0, 0, 0, loc) // 2024-01-01 is Monday.
	tests := []struct {
		name           string
		now            time.Time
		wantPaused     bool
		wantNext       time.Time
		wantNextPaused bool
	}{
		{
			name:           "before start",
			now:            monday.Add(8*time.Hour + 59*time.Minute),
			wantPaused:     false,
			wantNext:       monday.Add(9 * time.Hour),
			wantNextPaused: true,
		},
		{
			name:           "at start",
			now:            monday.Add(9 * time.Hour),
			wantPaused:     true,
			wantNext:       monday.Add(18 * time.Hour),
			wantNextPaused: false,
		},
		{
			name:           "during day",
			now:            monday.Add(12*time.Hour + 30*time.Minute),
			wantPaused:     true,
			wantNext:       monday.Add(18 * time.Hour),
			wantNextPaused: false,
		},
		{
			name:           "at end",
			now:            monday.Add(18 * time.Hour),
			wantPaused:     false,
			wantNext:       time.Date(2024, 1, 2, 9, 0, 0, 0, loc),
			wantNextPaused: true,
		},
		{
			name:           "saturday morning",
			now:            time.Date(2024, 1, 6, 10, 0, 0, 0, loc),
			wantPaused:     false,
			wantNext:       time.Date(2024, 1, 8, 9, 0, 0, 0, loc),
			wantNextPaused: true,
		},
		{
			name:           "sunday evening",
			now:            time.Date(2024, 1, 7, 20, 0, 0, 0, loc),
			wantPaused:     false,
			wantNext:       time.Date(2024, 1, 8, 9, 0, 0, 0, loc),
			wantNextPaused: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state, err := Evaluate(workdaySchedule(), tc.now)
			if err != nil {
				t.Fatal(err)
			}
			if state.Paused != tc.wantPaused {
				t.Errorf("Paused = %v, want %v", state.Paused, tc.wantPaused)
			}
			if !state.NextTransition.Equal(tc.wantNext) {
				t.Errorf("NextTransition = %s, want %s", state.NextTransition, tc.wantNext)
			}
			if state.NextPaused != tc.wantNextPaused {
				t.Errorf("NextPaused = %v, want %v", state.NextPaused, tc.wantNextPaused)
			}
		})
	}
}

func TestOvernightWindowCrossesMidnight(t *testing.T) {
	loc := time.UTC
	schedule := config.FolderSchedule{
		Enabled:  true,
		Timezone: "UTC",
		Windows: []config.ScheduleWindow{{
			Days:  config.ScheduleDays{config.ScheduleDayMonday},
			Start: "22:00",
			End:   "06:00",
		}},
	}
	monday := time.Date(2024, 1, 1, 0, 0, 0, 0, loc)

	tests := []struct {
		name       string
		now        time.Time
		wantPaused bool
		wantNext   time.Time
	}{
		{name: "monday night", now: monday.Add(23 * time.Hour), wantPaused: true, wantNext: monday.AddDate(0, 0, 1).Add(6 * time.Hour)},
		{name: "tuesday early", now: monday.AddDate(0, 0, 1).Add(5 * time.Hour), wantPaused: true, wantNext: monday.AddDate(0, 0, 1).Add(6 * time.Hour)},
		{name: "tuesday morning", now: monday.AddDate(0, 0, 1).Add(7 * time.Hour), wantPaused: false, wantNext: monday.AddDate(0, 0, 7).Add(22 * time.Hour)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state, err := Evaluate(schedule, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			if state.Paused != tc.wantPaused {
				t.Errorf("Paused = %v, want %v", state.Paused, tc.wantPaused)
			}
			if !state.NextTransition.Equal(tc.wantNext) {
				t.Errorf("NextTransition = %s, want %s", state.NextTransition, tc.wantNext)
			}
		})
	}
}

func TestDisabledScheduleHasNoTransition(t *testing.T) {
	state, err := Evaluate(config.FolderSchedule{Enabled: false}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if state.Paused || !state.NextTransition.IsZero() || state.NextPaused {
		t.Fatalf("unexpected disabled state: %#v", state)
	}
}

func TestInvalidScheduleReturnsError(t *testing.T) {
	_, err := Evaluate(config.FolderSchedule{
		Enabled: true,
		Windows: []config.ScheduleWindow{{Days: config.ScheduleDays{"mon"}, Start: "bad", End: "18:00"}},
	}, time.Now())
	if err == nil {
		t.Fatal("expected invalid schedule error")
	}
}
