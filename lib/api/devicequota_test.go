// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/model"
	modelmocks "github.com/syncthing/syncthing/lib/model/mocks"
	"github.com/syncthing/syncthing/lib/protocol"
)

func newCodexDeviceQuotaTestService(t *testing.T, m *modelmocks.Model) *service {
	t.Helper()
	cfg := newMockedConfig()
	svc := New(
		protocol.LocalDeviceID, cfg, "", "syncthing", m,
		nil, nil, events.NoopLogger, nil, nil, nil, nil, nil, nil, false, nil,
	).(*service)
	return svc
}

func TestCodexGetDeviceQuotaSingle(t *testing.T) {
	m := new(modelmocks.Model)
	want := model.DeviceQuotaState{
		DeviceID:  dev1,
		Limit:     1024,
		Used:      768,
		Blocked:   false,
		Remaining: 256,
	}
	m.DeviceQuotaReturns(want)
	s := newCodexDeviceQuotaTestService(t, m)

	req := httptest.NewRequest(http.MethodGet, "/rest/devicequota?device="+dev1.String(), nil)
	rec := httptest.NewRecorder()
	s.getDeviceQuota(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got model.DeviceQuotaState
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("quota state = %+v, want %+v", got, want)
	}
	if calls := m.DeviceQuotaCallCount(); calls != 1 {
		t.Fatalf("DeviceQuota calls = %d, want 1", calls)
	}
	if args := m.DeviceQuotaArgsForCall(0); args != dev1 {
		t.Fatalf("device argument = %v, want %v", args, dev1)
	}
}

func TestCodexGetDeviceQuotaAll(t *testing.T) {
	m := new(modelmocks.Model)
	want := map[protocol.DeviceID]model.DeviceQuotaState{
		dev1: {DeviceID: dev1, Limit: 100, Used: 100, Blocked: true},
	}
	m.DeviceQuotasReturns(want)
	s := newCodexDeviceQuotaTestService(t, m)

	req := httptest.NewRequest(http.MethodGet, "/rest/devicequota", nil)
	rec := httptest.NewRecorder()
	s.getDeviceQuota(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got map[protocol.DeviceID]model.DeviceQuotaState
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got[dev1] != want[dev1] {
		t.Fatalf("quotas = %+v, want %+v", got, want)
	}
}

func TestCodexGetDeviceQuotaInvalidDevice(t *testing.T) {
	m := new(modelmocks.Model)
	s := newCodexDeviceQuotaTestService(t, m)

	req := httptest.NewRequest(http.MethodGet, "/rest/devicequota?device=not-a-device-id", nil)
	rec := httptest.NewRecorder()
	s.getDeviceQuota(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if m.DeviceQuotaCallCount() != 0 {
		t.Fatal("model should not be called for an invalid device ID")
	}
}
