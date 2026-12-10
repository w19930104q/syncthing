// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package schedule contains the recurring weekday/time window planner used by
// folder pause schedules.
package schedule

import (
	"fmt"
	"sort"
	"time"

	"github.com/syncthing/syncthing/lib/config"
)

// State is the evaluated schedule state at a point in time.
type State struct {
	// Paused is true when at least one configured pause window contains now.
	Paused bool `json:"paused"`
	// NextTransition is the next window start or end after Now. It is zero
	// when the schedule is disabled or has no windows.
	NextTransition time.Time `json:"nextTransition,omitempty"`
	// NextPaused is the schedule state immediately after NextTransition.
	NextPaused bool `json:"nextPaused"`
	// Now is the time used for evaluation.
	Now time.Time `json:"now"`
}

type compiledWindow struct {
	days     map[time.Weekday]bool
	startMin int
	endMin   int
	location *time.Location
}

// Schedule is a validated, compiled FolderSchedule.
type Schedule struct {
	location *time.Location
	windows  []compiledWindow
}

// Compile validates and compiles a folder schedule.
func Compile(cfg config.FolderSchedule) (*Schedule, error) {
	// Normalize a copy so callers passing a literal are not surprised by
	// mutation while callers using the prepared config keep canonical data.
	normalized := cfg
	if err := normalized.Normalize(); err != nil {
		return nil, err
	}
	loc, err := config.ScheduleLocation(normalized.Timezone)
	if err != nil {
		return nil, err
	}

	s := &Schedule{location: loc}
	for _, window := range normalized.Windows {
		startMin, err := config.ParseScheduleClock(window.Start)
		if err != nil {
			return nil, fmt.Errorf("start time: %w", err)
		}
		endMin, err := config.ParseScheduleClock(window.End)
		if err != nil {
			return nil, fmt.Errorf("end time: %w", err)
		}
		days := make(map[time.Weekday]bool, len(window.Days))
		for _, day := range window.Days {
			wd, ok := canonicalWeekday(day)
			if !ok {
				return nil, fmt.Errorf("unknown weekday %q", day)
			}
			days[wd] = true
		}
		s.windows = append(s.windows, compiledWindow{
			days:     days,
			startMin: startMin,
			endMin:   endMin,
			location: loc,
		})
	}
	return s, nil
}

// Evaluate evaluates a schedule at now.
func Evaluate(cfg config.FolderSchedule, now time.Time) (State, error) {
	s, err := Compile(cfg)
	if err != nil {
		return State{}, err
	}
	return s.Evaluate(now), nil
}

// Evaluate evaluates the compiled schedule at now.
func (s *Schedule) Evaluate(now time.Time) State {
	state := State{Now: now}
	if s == nil || len(s.windows) == 0 {
		return state
	}

	nowInLocation := now.In(s.location)
	state.Paused = s.contains(nowInLocation)

	boundaries := s.boundaries(nowInLocation)
	if len(boundaries) == 0 {
		return state
	}
	state.NextTransition = boundaries[0]
	state.NextPaused = s.contains(state.NextTransition.In(s.location))
	return state
}

func (s *Schedule) contains(now time.Time) bool {
	for _, window := range s.windows {
		if window.contains(now) {
			return true
		}
	}
	return false
}

func (w compiledWindow) contains(now time.Time) bool {
	// Check occurrences starting up to one week before now. An interval is
	// shorter than 24 hours, so an eight-day lookback is sufficient.
	for offset := -8; offset <= 1; offset++ {
		day := now.AddDate(0, 0, offset)
		if !w.days[day.Weekday()] {
			continue
		}
		start := atClock(day, w.startMin, w.location)
		end := w.end(start)
		if !now.Before(start) && now.Before(end) {
			return true
		}
	}
	return false
}

func (s *Schedule) boundaries(now time.Time) []time.Time {
	var boundaries []time.Time
	seen := make(map[int64]bool)
	add := func(t time.Time) {
		if !t.After(now) {
			return
		}
		key := t.UnixNano()
		if seen[key] {
			return
		}
		seen[key] = true
		boundaries = append(boundaries, t)
	}

	// Include the preceding week so an overnight window that started on a
	// selected weekday can contribute its end boundary on the following day.
	// The future range covers the longest weekly recurrence plus rounding.
	for offset := -8; offset <= 8; offset++ {
		day := now.AddDate(0, 0, offset)
		for _, window := range s.windows {
			if !window.days[day.Weekday()] {
				continue
			}
			start := atClock(day, window.startMin, window.location)
			end := window.end(start)
			add(start)
			add(end)
		}
	}
	sort.Slice(boundaries, func(i, j int) bool {
		return boundaries[i].Before(boundaries[j])
	})
	return boundaries
}

func (w compiledWindow) end(start time.Time) time.Time {
	if w.endMin > w.startMin {
		return atClock(start, w.endMin, w.location)
	}
	// End at or before the start clock means the interval crosses midnight.
	// 24:00 is represented as minute 1440 and is naturally the next midnight
	// when passed to time.Date, but it is greater than every normal start.
	if w.endMin == 1440 {
		return atClock(start, 1440, w.location)
	}
	return atClock(start.AddDate(0, 0, 1), w.endMin, w.location)
}

func atClock(day time.Time, minutes int, loc *time.Location) time.Time {
	if minutes == 1440 {
		return time.Date(day.Year(), day.Month(), day.Day(), 24, 0, 0, 0, loc)
	}
	return time.Date(day.Year(), day.Month(), day.Day(), minutes/60, minutes%60, 0, 0, loc)
}

func canonicalWeekday(day string) (time.Weekday, bool) {
	switch day {
	case config.ScheduleDaySunday:
		return time.Sunday, true
	case config.ScheduleDayMonday:
		return time.Monday, true
	case config.ScheduleDayTuesday:
		return time.Tuesday, true
	case config.ScheduleDayWednesday:
		return time.Wednesday, true
	case config.ScheduleDayThursday:
		return time.Thursday, true
	case config.ScheduleDayFriday:
		return time.Friday, true
	case config.ScheduleDaySaturday:
		return time.Saturday, true
	default:
		return 0, false
	}
}
