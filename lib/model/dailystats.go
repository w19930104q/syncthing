// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package model

import (
	"context"
	"log/slog"
	"time"

	"github.com/syncthing/syncthing/lib/protocol"
)

// recordSyncedFile feeds a successfully finished regular file into the
// daily per-folder/per-device statistics.
//
// The device dimension is the peer that supplied the most network-fetched
// blocks for the file. In the common case (a fresh sync from one peer) all
// blocks come from that peer. Files whose blocks were entirely reused or
// copied from local data have no remote source and are not attributed to a
// device bucket.
//
// This is invoked once per finished file completion. Pausing a folder or
// device cancels unfinished pulls; after resume the pull is retried, but a
// file that already reached the finish stage is not recorded again because
// the completion hook runs only when performFinish succeeds. The counters
// are persisted by the store, so a restart does not lose or duplicate them.
func (m *model) recordSyncedFile(state *sharedPullerState) {
	if m == nil || m.dailyStats == nil || state == nil {
		return
	}
	if state.file.Type != protocol.FileInfoTypeFile {
		return
	}
	device := state.primaryPullSource()
	if device == (protocol.DeviceID{}) {
		// No network blocks were fetched for this completion (for example a
		// zero-byte file or all blocks served from local copies). There is
		// no remote device to attribute the volume to.
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := m.dailyStats.RecordFile(ctx, time.Now(), state.folder, device.String(), state.file.Size); err != nil {
		slog.Debug("Failed to record daily sync statistics",
			slog.String("folder", state.folder),
			slog.String("file", state.file.Name),
			slog.String("device", device.String()),
			slog.Any("error", err))
	}
}
