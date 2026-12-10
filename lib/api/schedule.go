// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"net/http"
	"time"

	"github.com/julienschmidt/httprouter"

	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/schedule"
)

// ScheduleStatus describes the evaluated schedule for one folder.
type ScheduleStatus struct {
	FolderID string `json:"folderID"`
	Label    string `json:"label"`
	Enabled  bool   `json:"enabled"`
	// FolderPaused is the persisted/configured folder pause bit. The embedded
	// State reports the schedule's computed state and next transition.
	FolderPaused bool `json:"folderPaused"`
	// Schedule is the normalized persisted configuration.
	Schedule config.FolderSchedule `json:"schedule"`
	schedule.State
}

type scheduleStatusResponse struct {
	Now     time.Time        `json:"now"`
	Folders []ScheduleStatus `json:"folders"`
}

func (s *service) getScheduleStatus(w http.ResponseWriter, _ *http.Request) {
	sendScheduleStatuses(w, s.cfg.FolderList(), time.Now())
}

func (s *service) getScheduleFolderStatus(w http.ResponseWriter, r *http.Request, p httprouter.Params) {
	folder, ok := s.cfg.Folder(p.ByName("id"))
	if !ok {
		http.Error(w, "No folder with given ID", http.StatusNotFound)
		return
	}
	sendScheduleStatuses(w, []config.FolderConfiguration{folder}, time.Now())
}

func sendScheduleStatuses(w http.ResponseWriter, folders []config.FolderConfiguration, now time.Time) {
	response := scheduleStatusResponse{
		Now:     now,
		Folders: make([]ScheduleStatus, 0, len(folders)),
	}
	for _, folder := range folders {
		state, err := schedule.Evaluate(folder.Schedule, now)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		response.Folders = append(response.Folders, ScheduleStatus{
			FolderID:     folder.ID,
			Label:        folder.Label,
			Enabled:      folder.Schedule.Enabled,
			FolderPaused: folder.Paused,
			Schedule:     folder.Schedule,
			State:        state,
		})
	}
	sendJSON(w, response)
}
