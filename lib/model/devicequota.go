// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package model

import (
	"encoding/json"
	"log/slog"
	"net/url"
	"sync"

	"github.com/syncthing/syncthing/internal/db"
	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/protocol"
)

const deviceQuotaLedgerPrefix = "devicequota/ledger/"

// DeviceQuotaState is the API and event representation of one device's
// receive quota. Used is the number of bytes in completed local files whose
// network blocks were attributed to the device. Pending is the size of block
// requests that have been reserved against the quota but not yet committed to
// a completed file.
type DeviceQuotaState struct {
	DeviceID  protocol.DeviceID `json:"deviceID"`
	Limit     int64             `json:"limit"`
	Used      int64             `json:"used"`
	Pending   int64             `json:"pending"`
	Blocked   bool              `json:"blocked"`
	Remaining int64             `json:"remaining"`
}

type deviceQuotaFileKey struct {
	folder string
	name   string
}

type deviceQuotaLedgerEntry struct {
	Folder        string           `json:"folder"`
	Name          string           `json:"name"`
	Contributions map[string]int64 `json:"contributions"`
}

type deviceQuotaTransition struct {
	device  protocol.DeviceID
	state   DeviceQuotaState
	blocked bool
}

// deviceQuotaTracker keeps the per-device byte ledger used by the receive
// quota feature. The ledger is keyed by folder and file name so that a file
// update replaces its previous attribution instead of adding the same bytes
// again. Block reservations are separate from committed usage and are rolled
// back when a request, block verification, write, or file finish fails.
type deviceQuotaTracker struct {
	kv     db.KV
	logger events.Logger

	mu      sync.Mutex
	limits  map[protocol.DeviceID]int64
	used    map[protocol.DeviceID]int64
	pending map[protocol.DeviceID]int64
	blocked map[protocol.DeviceID]bool
	files   map[deviceQuotaFileKey]map[protocol.DeviceID]int64
}

func newDeviceQuotaTracker(kv db.KV, logger events.Logger, limits map[protocol.DeviceID]int64) *deviceQuotaTracker {
	t := &deviceQuotaTracker{
		kv:      kv,
		logger:  logger,
		limits:  make(map[protocol.DeviceID]int64),
		used:    make(map[protocol.DeviceID]int64),
		pending: make(map[protocol.DeviceID]int64),
		blocked: make(map[protocol.DeviceID]bool),
		files:   make(map[deviceQuotaFileKey]map[protocol.DeviceID]int64),
	}
	for deviceID, limit := range limits {
		if limit > 0 {
			t.limits[deviceID] = limit
		}
	}
	t.loadLedger()

	for deviceID := range t.limits {
		t.blocked[deviceID] = t.stateLocked(deviceID).Blocked
	}
	return t
}

func (t *deviceQuotaTracker) loadLedger() {
	if t.kv == nil {
		return
	}
	it, errFn := t.kv.PrefixKV(deviceQuotaLedgerPrefix)
	for kv := range it {
		var entry deviceQuotaLedgerEntry
		if err := json.Unmarshal(kv.Value, &entry); err != nil {
			slog.Warn("Failed to decode device quota ledger entry", "key", kv.Key, "error", err)
			continue
		}
		key := deviceQuotaFileKey{folder: entry.Folder, name: entry.Name}
		contributions := make(map[protocol.DeviceID]int64, len(entry.Contributions))
		for deviceString, size := range entry.Contributions {
			deviceID, err := protocol.DeviceIDFromString(deviceString)
			if err != nil {
				slog.Warn("Ignoring invalid device ID in device quota ledger", "device", deviceString, "error", err)
				continue
			}
			if size <= 0 {
				continue
			}
			contributions[deviceID] += size
			t.used[deviceID] += size
		}
		if len(contributions) > 0 {
			t.files[key] = contributions
		}
	}
	if err := errFn(); err != nil {
		slog.Warn("Failed to load device quota ledger", "error", err)
	}
}

func (t *deviceQuotaTracker) state(deviceID protocol.DeviceID) DeviceQuotaState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stateLocked(deviceID)
}

func (t *deviceQuotaTracker) states() map[protocol.DeviceID]DeviceQuotaState {
	t.mu.Lock()
	defer t.mu.Unlock()

	result := make(map[protocol.DeviceID]DeviceQuotaState)
	add := func(deviceID protocol.DeviceID) {
		if _, ok := result[deviceID]; ok {
			return
		}
		result[deviceID] = t.stateLocked(deviceID)
	}
	for deviceID := range t.limits {
		add(deviceID)
	}
	for deviceID, size := range t.used {
		if size != 0 {
			add(deviceID)
		}
	}
	for deviceID, size := range t.pending {
		if size != 0 {
			add(deviceID)
		}
	}
	for deviceID, blocked := range t.blocked {
		if blocked {
			add(deviceID)
		}
	}
	return result
}

func (t *deviceQuotaTracker) isBlocked(deviceID protocol.DeviceID) bool {
	return t.state(deviceID).Blocked
}

func (t *deviceQuotaTracker) stateLocked(deviceID protocol.DeviceID) DeviceQuotaState {
	limit := t.limits[deviceID]
	used := t.used[deviceID]
	pending := t.pending[deviceID]
	accounted := used + pending
	remaining := limit - accounted
	if limit == 0 || remaining < 0 {
		remaining = 0
	}
	return DeviceQuotaState{
		DeviceID:  deviceID,
		Limit:     limit,
		Used:      used,
		Pending:   pending,
		Blocked:   limit > 0 && accounted >= limit,
		Remaining: remaining,
	}
}

// reserve atomically checks the quota and reserves size bytes for a block
// request. A false result means the request must not be sent.
func (t *deviceQuotaTracker) reserve(deviceID protocol.DeviceID, size int64) bool {
	if size <= 0 {
		return true
	}
	t.mu.Lock()
	limit := t.limits[deviceID]
	if limit > 0 && t.used[deviceID]+t.pending[deviceID]+size > limit {
		changes := t.refreshBlockedLocked()
		t.mu.Unlock()
		t.emitTransitions(changes)
		return false
	}
	t.pending[deviceID] += size
	changes := t.refreshBlockedLocked()
	t.mu.Unlock()
	t.emitTransitions(changes)
	return true
}

func (t *deviceQuotaTracker) discardPending(deviceID protocol.DeviceID, size int64) {
	if size <= 0 {
		return
	}
	t.mu.Lock()
	if current := t.pending[deviceID]; current >= size {
		t.pending[deviceID] = current - size
	} else {
		t.pending[deviceID] = 0
	}
	changes := t.refreshBlockedLocked()
	t.mu.Unlock()
	t.emitTransitions(changes)
}

func (t *deviceQuotaTracker) setLimit(deviceID protocol.DeviceID, limit int64) {
	t.mu.Lock()
	if limit > 0 {
		t.limits[deviceID] = limit
	} else {
		delete(t.limits, deviceID)
	}
	changes := t.refreshBlockedLocked()
	t.mu.Unlock()
	t.emitTransitions(changes)
}

// commitFile replaces the attribution ledger for one completed file. The
// charges are the bytes actually received from each device for network blocks
// in this file. Reservations for those bytes are converted into committed
// usage. Repeated completion of the same file therefore does not accumulate.
func (t *deviceQuotaTracker) commitFile(folder, name string, charges map[protocol.DeviceID]int64) {
	key := deviceQuotaFileKey{folder: folder, name: name}

	t.mu.Lock()
	for deviceID, size := range charges {
		if size <= 0 {
			continue
		}
		if current := t.pending[deviceID]; current >= size {
			t.pending[deviceID] = current - size
		} else {
			t.pending[deviceID] = 0
		}
	}

	old := t.files[key]
	for deviceID, size := range old {
		t.used[deviceID] -= size
		if t.used[deviceID] <= 0 {
			delete(t.used, deviceID)
		}
	}
	delete(t.files, key)

	contributions := make(map[protocol.DeviceID]int64, len(charges))
	for deviceID, size := range charges {
		if size <= 0 {
			continue
		}
		contributions[deviceID] += size
		t.used[deviceID] += size
	}
	if len(contributions) > 0 {
		t.files[key] = contributions
	}

	entry := t.ledgerEntryLocked(key, contributions)
	changes := t.refreshBlockedLocked()
	t.mu.Unlock()

	if len(contributions) > 0 {
		t.saveLedgerEntry(key, entry)
	} else {
		t.deleteLedgerEntry(key)
	}
	t.emitTransitions(changes)
}

// releaseFile removes all quota attribution for a file that is no longer
// present in the local index. It is idempotent.
func (t *deviceQuotaTracker) releaseFile(folder, name string) {
	key := deviceQuotaFileKey{folder: folder, name: name}

	t.mu.Lock()
	contributions, ok := t.files[key]
	if !ok {
		t.mu.Unlock()
		return
	}
	for deviceID, size := range contributions {
		t.used[deviceID] -= size
		if t.used[deviceID] <= 0 {
			delete(t.used, deviceID)
		}
	}
	delete(t.files, key)
	changes := t.refreshBlockedLocked()
	t.mu.Unlock()

	t.deleteLedgerEntry(key)
	t.emitTransitions(changes)
}

// observeLocalFile reconciles quota with a file update written by the folder
// database updater. Ignored and otherwise invalid entries never own quota
// bytes; deleted local entries release their attribution so deleting local
// content can resume a device.
func (t *deviceQuotaTracker) observeLocalFile(folder string, file protocol.FileInfo) {
	if file.IsInvalid() {
		return
	}
	if file.IsDeleted() {
		t.releaseFile(folder, file.Name)
	}
}

func (t *deviceQuotaTracker) removeDevice(deviceID protocol.DeviceID) {
	t.mu.Lock()
	var deletedKeys []deviceQuotaFileKey
	var updatedEntries []deviceQuotaLedgerEntry
	for key, contributions := range t.files {
		size, ok := contributions[deviceID]
		if !ok {
			continue
		}
		delete(contributions, deviceID)
		t.used[deviceID] -= size
		if t.used[deviceID] <= 0 {
			delete(t.used, deviceID)
		}
		if len(contributions) == 0 {
			delete(t.files, key)
			deletedKeys = append(deletedKeys, key)
		} else {
			updatedEntries = append(updatedEntries, t.ledgerEntryLocked(key, contributions))
		}
	}
	delete(t.limits, deviceID)
	delete(t.used, deviceID)
	delete(t.pending, deviceID)
	delete(t.blocked, deviceID)
	t.mu.Unlock()

	for _, key := range deletedKeys {
		t.deleteLedgerEntry(key)
	}
	for _, entry := range updatedEntries {
		key := deviceQuotaFileKey{folder: entry.Folder, name: entry.Name}
		t.saveLedgerEntry(key, entry)
	}
}

func (t *deviceQuotaTracker) removeFolder(folder string) {
	t.mu.Lock()
	var removed []deviceQuotaFileKey
	for key, contributions := range t.files {
		if key.folder != folder {
			continue
		}
		for deviceID, size := range contributions {
			t.used[deviceID] -= size
			if t.used[deviceID] <= 0 {
				delete(t.used, deviceID)
			}
		}
		delete(t.files, key)
		removed = append(removed, key)
	}
	changes := t.refreshBlockedLocked()
	t.mu.Unlock()

	for _, key := range removed {
		t.deleteLedgerEntry(key)
	}
	t.emitTransitions(changes)
}

func (t *deviceQuotaTracker) ledgerEntryLocked(key deviceQuotaFileKey, contributions map[protocol.DeviceID]int64) deviceQuotaLedgerEntry {
	entry := deviceQuotaLedgerEntry{
		Folder:        key.folder,
		Name:          key.name,
		Contributions: make(map[string]int64, len(contributions)),
	}
	for deviceID, size := range contributions {
		entry.Contributions[deviceID.String()] = size
	}
	return entry
}

func (t *deviceQuotaTracker) saveLedgerEntry(key deviceQuotaFileKey, entry deviceQuotaLedgerEntry) {
	if t.kv == nil {
		return
	}
	bs, err := json.Marshal(entry)
	if err != nil {
		slog.Warn("Failed to encode device quota ledger entry", "folder", key.folder, "name", key.name, "error", err)
		return
	}
	if err := t.kv.PutKV(quotaLedgerKey(key), bs); err != nil {
		slog.Warn("Failed to persist device quota ledger entry", "folder", key.folder, "name", key.name, "error", err)
	}
}

func (t *deviceQuotaTracker) deleteLedgerEntry(key deviceQuotaFileKey) {
	if t.kv == nil {
		return
	}
	if err := t.kv.DeleteKV(quotaLedgerKey(key)); err != nil {
		slog.Warn("Failed to delete device quota ledger entry", "folder", key.folder, "name", key.name, "error", err)
	}
}

func quotaLedgerKey(key deviceQuotaFileKey) string {
	return deviceQuotaLedgerPrefix + url.QueryEscape(key.folder) + "/" + url.QueryEscape(key.name)
}

// refreshBlockedLocked updates the blocked cache and returns states whose
// blocked status changed. Callers must hold t.mu.
func (t *deviceQuotaTracker) refreshBlockedLocked() []deviceQuotaTransition {
	deviceIDs := make(map[protocol.DeviceID]struct{})
	for deviceID := range t.limits {
		deviceIDs[deviceID] = struct{}{}
	}
	for deviceID := range t.used {
		deviceIDs[deviceID] = struct{}{}
	}
	for deviceID := range t.pending {
		deviceIDs[deviceID] = struct{}{}
	}
	for deviceID := range t.blocked {
		deviceIDs[deviceID] = struct{}{}
	}

	var transitions []deviceQuotaTransition
	for deviceID := range deviceIDs {
		state := t.stateLocked(deviceID)
		wasBlocked := t.blocked[deviceID]
		if state.Blocked == wasBlocked {
			continue
		}
		t.blocked[deviceID] = state.Blocked
		transitions = append(transitions, deviceQuotaTransition{
			device:  deviceID,
			state:   state,
			blocked: state.Blocked,
		})
	}
	return transitions
}

func (t *deviceQuotaTracker) emitTransitions(transitions []deviceQuotaTransition) {
	if t.logger == nil {
		return
	}
	for _, transition := range transitions {
		eventType := events.DeviceQuotaExceeded
		if !transition.blocked {
			eventType = events.DeviceQuotaResumed
		}
		t.logger.Log(eventType, map[string]any{
			"device": transition.device.String(),
			"state":  transition.state,
		})
	}
}
