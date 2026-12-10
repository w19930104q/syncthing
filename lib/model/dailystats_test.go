// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package model

import (
	"context"
	"testing"
	"time"

	"github.com/syncthing/syncthing/lib/dailystats"
	"github.com/syncthing/syncthing/lib/protocol"
)

// TestRecordSyncedFileAttribution verifies that a finished regular file is
// recorded once in the daily cube, attributed to the peer that supplied the
// most network blocks, with the file's logical size.
func TestRecordSyncedFileAttribution(t *testing.T) {
	w, fcfg := newDefaultCfgWrapper(t)
	m := setupModel(t, w)
	defer cleanupModel(m)

	state := &sharedPullerState{
		file: protocol.FileInfo{
			Name: "big-file.bin",
			Size: 4096,
			Type: protocol.FileInfoTypeFile,
		},
		folder:      fcfg.ID,
		pullSources: make(map[protocol.DeviceID]int64),
	}
	// device1 supplies most blocks; device2 a smaller share.
	state.recordPullSource(device1, 3000)
	state.recordPullSource(device2, 1000)

	m.recordSyncedFile(state)

	rows, err := m.dailyStats.Query(context.Background(), dailystats.QueryParams{
		Start: time.Now(),
		End:   time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected exactly one bucket, got %+v", rows)
	}
	r := rows[0]
	if r.Folder != fcfg.ID {
		t.Errorf("folder = %q, want %q", r.Folder, fcfg.ID)
	}
	if r.Device != device1.String() {
		t.Errorf("device = %q, want primary source %q", r.Device, device1.String())
	}
	if r.Files != 1 || r.Bytes != 4096 {
		t.Errorf("counters = (%d files, %d bytes), want (1, 4096)", r.Files, r.Bytes)
	}

	// A second completion for the same day/folder/device accumulates; this
	// is the behavior that makes pause/resume and repeated syncs sum up
	// correctly without replacing prior totals.
	m.recordSyncedFile(state)
	rows, err = m.dailyStats.Query(context.Background(), dailystats.QueryParams{
		Start:  time.Now(),
		End:    time.Now(),
		Folder: fcfg.ID,
		Device: device1.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Files != 2 || rows[0].Bytes != 8192 {
		t.Fatalf("accumulation wrong: %+v", rows)
	}
}

// TestRecordSyncedFileSkipsNonNetworkItems ensures directories and files
// with no remote block source are not attributed to a device bucket.
func TestRecordSyncedFileSkipsNonNetworkItems(t *testing.T) {
	w, fcfg := newDefaultCfgWrapper(t)
	m := setupModel(t, w)
	defer cleanupModel(m)

	dirState := &sharedPullerState{
		file:   protocol.FileInfo{Name: "a-dir", Type: protocol.FileInfoTypeDirectory},
		folder: fcfg.ID,
	}
	m.recordSyncedFile(dirState)

	localOnly := &sharedPullerState{
		file:        protocol.FileInfo{Name: "local.bin", Size: 100, Type: protocol.FileInfoTypeFile},
		folder:      fcfg.ID,
		pullSources: make(map[protocol.DeviceID]int64),
	}
	m.recordSyncedFile(localOnly)

	rows, err := m.dailyStats.Query(context.Background(), dailystats.QueryParams{
		Start: time.Now().Add(-24 * time.Hour),
		End:   time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected no buckets for non-network items, got %+v", rows)
	}
}

// TestPrimaryPullSourceSelection checks the source aggregation helper.
func TestPrimaryPullSourceSelection(t *testing.T) {
	s := newSharedPullerState(protocol.FileInfo{}, nil, "f", "tmp", nil, nil, false, false, protocol.FileInfo{}, false, false)
	if got := s.primaryPullSource(); got != (protocol.DeviceID{}) {
		t.Fatalf("expected zero device with no sources, got %v", got)
	}
	s.recordPullSource(device1, 10)
	s.recordPullSource(device2, 99)
	if got := s.primaryPullSource(); got != device2 {
		t.Fatalf("expected device2 as primary, got %v", got)
	}
}
