// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package schedule

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/config"
)

type fakeConfigWrapper struct {
	config.Wrapper
	folders []config.FolderConfiguration
}

func (f *fakeConfigWrapper) RawCopy() config.Configuration {
	return config.Configuration{Folders: f.folders}
}

func (f *fakeConfigWrapper) Subscribe(config.Committer) config.Configuration {
	return f.RawCopy()
}

func (f *fakeConfigWrapper) Unsubscribe(config.Committer) {}

type recordedApply struct {
	folder string
	paused bool
}

func newTestScheduler(t *testing.T, folders []config.FolderConfiguration, now func() time.Time) (*Scheduler, *[]recordedApply, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var calls []recordedApply
	cfg := &fakeConfigWrapper{folders: folders}
	s := NewScheduler(cfg,
		WithClock(now),
		WithPollInterval(time.Hour),
		WithApplier(func(_ context.Context, folderID string, paused bool) error {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, recordedApply{folder: folderID, paused: paused})
			return nil
		}),
	)
	return s, &calls, &mu
}

func utcWorkdaySchedule() config.FolderSchedule {
	schedule := workdaySchedule()
	schedule.Timezone = "UTC"
	return schedule
}

func TestSchedulerOnlyAppliesAtTransitionsAndKeepsManualPause(t *testing.T) {
	loc := time.UTC
	mondayTen := time.Date(2024, 1, 1, 10, 0, 0, 0, loc)
	current := mondayTen
	folders := []config.FolderConfiguration{{
		ID:       "default",
		Paused:   true, // Manually paused before startup while the schedule also says pause.
		Schedule: utcWorkdaySchedule(),
	}}
	s, calls, mu := newTestScheduler(t, folders, func() time.Time { return current })

	s.reconcile(context.Background(), s.cfg.RawCopy())
	mu.Lock()
	if len(*calls) != 0 {
		mu.Unlock()
		t.Fatalf("startup should not apply when config already matches schedule: %+v", *calls)
	}
	mu.Unlock()

	// The user manually resumes while the scheduled pause window is active.
	folders[0].Paused = false
	s.tick(context.Background())
	mu.Lock()
	if len(*calls) != 0 {
		mu.Unlock()
		t.Fatalf("scheduler overrode a manual pause change: %+v", *calls)
	}
	mu.Unlock()

	// At 18:00 the schedule transitions to resume and the scheduler applies it.
	current = time.Date(2024, 1, 1, 18, 0, 0, 0, loc)
	s.tick(context.Background())
	mu.Lock()
	if len(*calls) != 1 || (*calls)[0] != (recordedApply{folder: "default", paused: false}) {
		got := append([]recordedApply(nil), *calls...)
		mu.Unlock()
		t.Fatalf("expected resume transition call, got %+v", got)
	}
	mu.Unlock()

	// At Tuesday 09:00 the next pause transition is applied.
	current = time.Date(2024, 1, 2, 9, 0, 0, 0, loc)
	s.tick(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 2 || (*calls)[1] != (recordedApply{folder: "default", paused: true}) {
		t.Fatalf("expected pause transition call, got %+v", *calls)
	}
}

func TestSchedulerStartupEnforcesCurrentSchedule(t *testing.T) {
	current := time.Date(2024, 1, 1, 10, 0, 0, 0, time.UTC)
	folders := []config.FolderConfiguration{{
		ID:       "default",
		Paused:   false,
		Schedule: utcWorkdaySchedule(),
	}}
	s, calls, mu := newTestScheduler(t, folders, func() time.Time { return current })
	s.reconcile(context.Background(), s.cfg.RawCopy())

	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 || (*calls)[0].paused != true {
		t.Fatalf("expected startup pause application, got %+v", *calls)
	}
}

func TestSchedulerReconcilesChangedSchedule(t *testing.T) {
	current := time.Date(2024, 1, 6, 10, 0, 0, 0, time.UTC) // Saturday.
	folders := []config.FolderConfiguration{{
		ID:       "default",
		Paused:   false,
		Schedule: utcWorkdaySchedule(), // Workdays only: Saturday is outside.
	}}
	s, calls, mu := newTestScheduler(t, folders, func() time.Time { return current })
	s.reconcile(context.Background(), s.cfg.RawCopy())

	mu.Lock()
	if len(*calls) != 0 {
		mu.Unlock()
		t.Fatalf("initial Saturday schedule should not pause: %+v", *calls)
	}
	mu.Unlock()

	folders[0].Schedule = config.FolderSchedule{
		Enabled:  true,
		Timezone: "UTC",
		Windows: []config.ScheduleWindow{{
			Days:  config.ScheduleDays{config.ScheduleDaySaturday, config.ScheduleDaySunday},
			Start: "09:00",
			End:   "18:00",
		}},
	}
	s.handleConfigChange(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 || (*calls)[0].paused != true {
		t.Fatalf("changed weekend schedule should be enforced immediately, got %+v", *calls)
	}
}
