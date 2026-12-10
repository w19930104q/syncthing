// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package config

import (
	"encoding/json"
	"encoding/xml"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestFolderScheduleNormalizeWorkdayPreset(t *testing.T) {
	schedule := FolderSchedule{
		Enabled:   true,
		Timezone:  "Asia/Shanghai",
		Weekdays:  ScheduleDays{"Mon-Fri"},
		StartTime: "09:00",
		EndTime:   "18:00",
	}
	if err := schedule.Normalize(); err != nil {
		t.Fatal(err)
	}
	if len(schedule.Windows) != 1 {
		t.Fatalf("expected one window, got %d: %#v", len(schedule.Windows), schedule.Windows)
	}
	window := schedule.Windows[0]
	wantDays := ScheduleDays{ScheduleDayMonday, ScheduleDayTuesday, ScheduleDayWednesday, ScheduleDayThursday, ScheduleDayFriday}
	if got := strings.Join(window.Days, ","); got != strings.Join(wantDays, ",") {
		t.Fatalf("days = %v, want %v", window.Days, wantDays)
	}
	if window.Start != "09:00" || window.End != "18:00" {
		t.Fatalf("times = %q-%q", window.Start, window.End)
	}
	if schedule.Weekdays != nil || schedule.Start != "" || schedule.End != "" {
		t.Fatalf("compatibility fields were not canonicalized: %#v", schedule)
	}
	if _, err := ScheduleLocation(schedule.Timezone); err != nil {
		t.Fatal(err)
	}
}

func TestFolderScheduleNormalizeFlexibleDayInputs(t *testing.T) {
	inputs := []struct {
		name string
		days ScheduleDays
		want []time.Weekday
	}{
		{name: "full names", days: ScheduleDays{"Monday", "Wednesday", "Friday"}, want: []time.Weekday{time.Monday, time.Wednesday, time.Friday}},
		{name: "numeric JSON style", days: ScheduleDays{"1", "3", "5"}, want: []time.Weekday{time.Monday, time.Wednesday, time.Friday}},
		{name: "range", days: ScheduleDays{"mon-fri"}, want: []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday}},
		{name: "chinese workdays", days: ScheduleDays{"工作日"}, want: []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday}},
		{name: "chinese weekend", days: ScheduleDays{"周末"}, want: []time.Weekday{time.Sunday, time.Saturday}},
	}
	for _, tc := range inputs {
		t.Run(tc.name, func(t *testing.T) {
			w := ScheduleWindow{Days: tc.days, Start: "22:00", End: "06:00"}
			if err := w.Normalize(); err != nil {
				t.Fatal(err)
			}
			if len(w.Days) != len(tc.want) {
				t.Fatalf("got %v, want %v", w.Days, tc.want)
			}
			for i, want := range tc.want {
				if got, ok := canonicalWeekday(w.Days[i]); !ok || got != want {
					t.Fatalf("day %d = %q (%v), want %v", i, w.Days[i], got, want)
				}
			}
		})
	}
}

func TestFolderScheduleRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name     string
		schedule FolderSchedule
	}{
		{name: "enabled without windows", schedule: FolderSchedule{Enabled: true}},
		{name: "bad time", schedule: FolderSchedule{Enabled: true, Windows: []ScheduleWindow{{Days: ScheduleDays{"mon"}, Start: "25:00", End: "18:00"}}}},
		{name: "equal times", schedule: FolderSchedule{Enabled: true, Windows: []ScheduleWindow{{Days: ScheduleDays{"mon"}, Start: "09:00", End: "09:00"}}}},
		{name: "unknown day", schedule: FolderSchedule{Enabled: true, Windows: []ScheduleWindow{{Days: ScheduleDays{"funday"}, Start: "09:00", End: "18:00"}}}},
		{name: "bad timezone", schedule: FolderSchedule{Enabled: true, Timezone: "Not/AZone", Windows: []ScheduleWindow{{Days: ScheduleDays{"mon"}, Start: "09:00", End: "18:00"}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.schedule.Normalize(); err == nil {
				t.Fatalf("expected error for %#v", tc.schedule)
			}
		})
	}
}

func TestFolderScheduleJSONAndXMLRoundTrip(t *testing.T) {
	original := FolderConfiguration{
		ID:   "default",
		Path: t.TempDir(),
		Schedule: FolderSchedule{
			Enabled:  true,
			Timezone: "UTC",
			Windows: []ScheduleWindow{{
				Days:  ScheduleDays{"mon", "tue", "wed", "thu", "fri"},
				Start: "09:00",
				End:   "18:00",
			}},
		},
	}

	jsonData, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var fromJSON FolderConfiguration
	if err := json.Unmarshal(jsonData, &fromJSON); err != nil {
		t.Fatal(err)
	}
	if err := fromJSON.Schedule.Normalize(); err != nil {
		t.Fatal(err)
	}
	if fromJSON.Schedule.Windows[0].Start != "09:00" || len(fromJSON.Schedule.Windows[0].Days) != 5 {
		t.Fatalf("JSON round trip changed schedule: %#v", fromJSON.Schedule)
	}

	xmlData, err := xml.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var fromXML FolderConfiguration
	if err := xml.Unmarshal(xmlData, &fromXML); err != nil {
		t.Fatal(err)
	}
	if err := fromXML.Schedule.Normalize(); err != nil {
		t.Fatal(err)
	}
	if got := fromXML.Schedule.Windows[0].Days; len(got) != 5 || got[0] != "mon" {
		t.Fatalf("XML round trip days = %v", got)
	}
	if fromXML.Schedule.Windows[0].End != "18:00" {
		t.Fatalf("XML round trip end = %q", fromXML.Schedule.Windows[0].End)
	}
}

func TestScheduleDaysUnmarshalNumericAndStringArray(t *testing.T) {
	var days ScheduleDays
	if err := json.Unmarshal([]byte(`[1,2,3,4,5]`), &days); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(days, ","); got != "mon,tue,wed,thu,fri" {
		t.Fatalf("numeric days = %s", got)
	}

	var stringDays ScheduleDays
	if err := json.Unmarshal([]byte(`"Monday-Friday"`), &stringDays); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stringDays, ","); got != "mon,tue,wed,thu,fri" {
		t.Fatalf("string range days = %s", got)
	}
}

func TestScheduleChangeDoesNotRequireFolderRestart(t *testing.T) {
	before := FolderConfiguration{
		ID:       "default",
		Label:    "Before",
		Group:    "group",
		Schedule: FolderSchedule{Enabled: false},
	}
	after := before
	after.Label = "After" // Label is also intentionally hot-reloadable.
	after.Group = "other-group"
	after.Schedule = FolderSchedule{
		Enabled: true,
		Windows: []ScheduleWindow{{
			Days:  ScheduleDays{"mon", "tue", "wed", "thu", "fri"},
			Start: "09:00",
			End:   "18:00",
		}},
	}

	beforeRestart := before.RequiresRestartOnly()
	afterRestart := after.RequiresRestartOnly()
	if !reflect.DeepEqual(beforeRestart, afterRestart) {
		t.Fatalf("schedule/label/group changes must be handled without folder restart:\nbefore=%#v\nafter=%#v", beforeRestart, afterRestart)
	}

	paused := before
	paused.Paused = true
	if reflect.DeepEqual(before.RequiresRestartOnly(), paused.RequiresRestartOnly()) {
		t.Fatal("pause state changes must still use the graceful folder restart/stop path")
	}
}
