// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/config"
)

func TestScheduleStatusResponse(t *testing.T) {
	now := time.Date(2024, time.January, 1, 10, 0, 0, 0, time.UTC) // Monday.
	folder := config.FolderConfiguration{
		ID:    "default",
		Label: "Default",
		Path:  t.TempDir(),
		Schedule: config.FolderSchedule{
			Enabled:  true,
			Timezone: "UTC",
			Windows: []config.ScheduleWindow{{
				Days: config.ScheduleDays{
					config.ScheduleDayMonday, config.ScheduleDayTuesday, config.ScheduleDayWednesday,
					config.ScheduleDayThursday, config.ScheduleDayFriday,
				},
				Start: "09:00",
				End:   "18:00",
			}},
		},
	}
	if err := folder.Schedule.Normalize(); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	sendScheduleStatuses(rec, []config.FolderConfiguration{folder}, now)

	if rec.Code != 200 {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	var response scheduleStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Folders) != 1 {
		t.Fatalf("expected one folder status, got %d", len(response.Folders))
	}
	status := response.Folders[0]
	if status.FolderID != folder.ID || !status.Enabled {
		t.Fatalf("unexpected status identity: %+v", status)
	}
	if !status.Paused {
		t.Error("expected schedule to be active at Monday 10:00 UTC")
	}
	wantNext := time.Date(2024, time.January, 1, 18, 0, 0, 0, time.UTC)
	if !status.NextTransition.Equal(wantNext) {
		t.Errorf("NextTransition = %s, want %s", status.NextTransition, wantNext)
	}
	if status.NextPaused {
		t.Error("transition at 18:00 should resume, not pause")
	}
}

func TestScheduleStatusInvalidSchedule(t *testing.T) {
	folder := config.FolderConfiguration{
		ID:   "bad",
		Path: t.TempDir(),
		Schedule: config.FolderSchedule{
			Enabled: true,
			Windows: []config.ScheduleWindow{{
				Days:  config.ScheduleDays{"mon"},
				Start: "not-a-time",
				End:   "18:00",
			}},
		},
	}
	rec := httptest.NewRecorder()
	sendScheduleStatuses(rec, []config.FolderConfiguration{folder}, time.Now())
	if rec.Code != 400 {
		t.Fatalf("expected 400 for invalid schedule, got %d (%s)", rec.Code, rec.Body.String())
	}
}
