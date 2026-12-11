// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package model

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syncthing/syncthing/internal/db/sqlite"
	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/fs"
	"github.com/syncthing/syncthing/lib/protocol"
)

type codexQuotaLogger struct {
	mu   sync.Mutex
	last events.EventType
}

func (l *codexQuotaLogger) Serve(context.Context) error { return nil }

func (l *codexQuotaLogger) Log(t events.EventType, _ any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last = t
}

func (l *codexQuotaLogger) Last() events.EventType {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

func (l *codexQuotaLogger) Subscribe(events.EventType) events.Subscription { return nil }

func newCodexQuotaTracker(t *testing.T, logger events.Logger, limits map[protocol.DeviceID]int64) (*deviceQuotaTracker, *sqlite.DB) {
	t.Helper()
	sdb, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	return newDeviceQuotaTracker(sdb, logger, limits), sdb
}

func TestCodexDeviceQuotaTrackerAccountingAndRecovery(t *testing.T) {
	logger := &codexQuotaLogger{}
	q, _ := newCodexQuotaTracker(t, logger, map[protocol.DeviceID]int64{device1: 100})

	if q.isBlocked(device1) {
		t.Fatal("device should not be blocked before usage")
	}
	if !q.reserve(device1, 60) {
		t.Fatal("reservation within limit should succeed")
	}
	if got := q.state(device1); got.Pending != 60 || got.Used != 0 || got.Blocked || got.Remaining != 40 {
		t.Fatalf("unexpected state after reservation: %+v", got)
	}
	if q.reserve(device1, 41) {
		t.Fatal("reservation exceeding the remaining quota should fail")
	}
	if !q.reserve(device1, 40) {
		t.Fatal("reservation using exactly the remaining quota should succeed")
	}
	if !q.isBlocked(device1) {
		t.Fatal("device should be blocked once reservations reach the limit")
	}

	// A failed retransmission/request releases its reservation.
	q.discardPending(device1, 40)
	if q.isBlocked(device1) {
		t.Fatal("releasing a failed reservation should clear the blocked state")
	}

	// Completing file a converts its successful block reservations into
	// committed usage.
	q.commitFile("folder", "a", map[protocol.DeviceID]int64{device1: 60})
	if got := q.state(device1); got.Used != 60 || got.Pending != 0 || got.Blocked || got.Remaining != 40 {
		t.Fatalf("unexpected state after committing file a: %+v", got)
	}

	// Completing the same file again with the same charges replaces the
	// ledger entry instead of adding a second copy.
	q.commitFile("folder", "a", map[protocol.DeviceID]int64{device1: 60})
	if got := q.state(device1); got.Used != 60 {
		t.Fatalf("repeated file completion must not duplicate quota: used=%d", got.Used)
	}

	q.commitFile("folder", "b", map[protocol.DeviceID]int64{device1: 40})
	if got := q.state(device1); got.Used != 100 || !got.Blocked {
		t.Fatalf("second file should reach the limit: %+v", got)
	}

	// Deleting one local file frees its attribution and resumes reception.
	q.releaseFile("folder", "a")
	if got := q.state(device1); got.Used != 40 || got.Blocked {
		t.Fatalf("deleting file a should release 60 bytes: %+v", got)
	}

	// A scan-observed local deletion goes through the same reconciliation.
	q.observeLocalFile("folder", protocol.FileInfo{Name: "b", Deleted: true})
	if got := q.state(device1); got.Used != 0 || got.Blocked {
		t.Fatalf("scan-observed deletion should release the remaining quota: %+v", got)
	}

	if got := logger.Last(); got != events.DeviceQuotaResumed {
		t.Fatalf("expected final resume event, got %v", got)
	}
}

func TestCodexDeviceQuotaTrackerIgnoresInvalidFiles(t *testing.T) {
	q, _ := newCodexQuotaTracker(t, nil, map[protocol.DeviceID]int64{device1: 100})

	ignored := protocol.FileInfo{Name: "ignored", LocalFlags: protocol.FlagLocalIgnored}
	q.observeLocalFile("folder", ignored)
	if got := q.state(device1); got.Used != 0 || got.Blocked {
		t.Fatalf("ignored file must not affect quota: %+v", got)
	}

	q.commitFile("folder", "real", map[protocol.DeviceID]int64{device1: 10})
	q.observeLocalFile("folder", protocol.FileInfo{Name: "ignored", LocalFlags: protocol.FlagLocalIgnored})
	if got := q.state(device1); got.Used != 10 {
		t.Fatalf("invalid update for another file must not release ledger: %+v", got)
	}
}

func TestCodexDeviceQuotaTrackerPersistsLedger(t *testing.T) {
	q1, sdb := newCodexQuotaTracker(t, nil, map[protocol.DeviceID]int64{device1: 100})
	q1.commitFile("folder", "a", map[protocol.DeviceID]int64{device1: 100})
	if !q1.isBlocked(device1) {
		t.Fatal("expected quota to be exceeded")
	}

	// A new tracker over the same database recovers the persisted ledger.
	q2 := newDeviceQuotaTracker(sdb, nil, map[protocol.DeviceID]int64{device1: 100})
	got := q2.state(device1)
	if got.Used != 100 || !got.Blocked {
		t.Fatalf("ledger was not recovered: %+v", got)
	}

	q2.releaseFile("folder", "a")
	if got := q2.state(device1); got.Used != 0 || got.Blocked {
		t.Fatalf("release after restart failed: %+v", got)
	}
}

func TestCodexDeviceQuotaTrackerLimitChangesAndDeviceRemoval(t *testing.T) {
	q, _ := newCodexQuotaTracker(t, nil, map[protocol.DeviceID]int64{device1: 100, device2: 100})
	q.commitFile("f", "a", map[protocol.DeviceID]int64{device1: 80, device2: 20})

	q.setLimit(device1, 50)
	if got := q.state(device1); !got.Blocked || got.Limit != 50 || got.Used != 80 {
		t.Fatalf("lowering limit should block an already over-quota device: %+v", got)
	}

	q.setLimit(device1, 0)
	if got := q.state(device1); got.Limit != 0 || got.Blocked {
		t.Fatalf("zero limit should mean unlimited: %+v", got)
	}

	q.removeDevice(device1)
	if _, ok := q.files[deviceQuotaFileKey{folder: "f", name: "a"}][device1]; ok {
		t.Fatal("device contribution should be removed from the ledger")
	}
	if got := q.state(device1); got.Used != 0 || got.Limit != 0 {
		t.Fatalf("removed device state should be cleared: %+v", got)
	}
	if got := q.state(device2); got.Used != 20 {
		t.Fatalf("other device quota should remain: %+v", got)
	}
}

func TestCodexPullBlockQuotaRejectsBeforeRequest(t *testing.T) {
	m, fc, fcfg := setupModelWithConnection(t)
	defer cleanupModel(m)

	runner, ok := m.folderRunners.Get(fcfg.ID)
	if !ok {
		t.Fatal("folder runner not registered")
	}
	f := runner.(*sendReceiveFolder)

	data := bytes.Repeat([]byte("quota-"), 1024)
	fc.addFile("quota-block-file", 0o644, protocol.FileInfoTypeFile, data)
	remoteFile := fc.files[len(fc.files)-1]
	if len(remoteFile.Blocks) != 1 {
		t.Fatalf("expected one block for %d bytes, got %d", len(data), len(remoteFile.Blocks))
	}

	// Make the remote block available to blockAvailability without going
	// through the index handler's asynchronous pull scheduling.
	if err := m.sdb.Update(fcfg.ID, device1, []protocol.FileInfo{remoteFile}); err != nil {
		t.Fatal(err)
	}

	m.deviceQuotas.setLimit(device1, 1)

	tempName := fs.TempName(remoteFile.Name)
	state := pullBlockState{
		sharedPullerState: newSharedPullerState(
			remoteFile, f.Filesystem(), fcfg.ID, tempName,
			remoteFile.Blocks, nil, false, false, protocol.FileInfo{}, false, false,
		),
		block: remoteFile.Blocks[0],
	}
	out := make(chan *sharedPullerState, 1)
	f.pullBlock(t.Context(), state, out)

	result := <-out
	err := result.failed()
	if err == nil || !strings.Contains(err.Error(), errDeviceQuotaExceeded.Error()) {
		t.Fatalf("expected quota error, got %v", err)
	}
	if calls := fc.RequestCallCount(); calls != 0 {
		t.Fatalf("expected no block request after quota rejection, got %d", calls)
	}
	if got := m.deviceQuotas.state(device1); got.Pending != 0 {
		t.Fatalf("rejected reservation should not remain pending: %+v", got)
	}
}

func TestCodexDeviceQuotaEndToEndDeleteResumes(t *testing.T) {
	m, fc, fcfg := setupModelWithConnection(t)
	tfs := fcfg.Filesystem()
	defer cleanupModelAndRemoveDir(m, tfs.URI())

	const name = "quota-e2e.txt"
	data := []byte("quota end-to-end content for deletion recovery")
	fc.addFile(name, 0o644, protocol.FileInfoTypeFile, data)
	fc.sendIndexUpdate()

	// The cap is exactly the size of the one block/file.
	m.deviceQuotas.setLimit(device1, int64(len(data)))

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		state := m.DeviceQuota(device1)
		if state.Used == int64(len(data)) && state.Blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	state := m.DeviceQuota(device1)
	if state.Used != int64(len(data)) || !state.Blocked {
		t.Fatalf("expected full file bytes charged and blocked, got %+v", state)
	}
	if err := equalContents(tfs, name, data); err != nil {
		t.Fatalf("synced file contents mismatch: %v", err)
	}

	// User deletes the local file; the next scan records the deletion and
	// the quota ledger releases the device contribution.
	if err := tfs.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := m.ScanFolder(fcfg.ID); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		state = m.DeviceQuota(device1)
		if state.Used == 0 && !state.Blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	state = m.DeviceQuota(device1)
	if state.Used != 0 || state.Blocked {
		t.Fatalf("deleting local file should release quota and resume, got %+v", state)
	}
}
