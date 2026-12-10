// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/syncthing/syncthing/lib/model/mocks"
)

func TestDBIgnoresLocalSyncPaths(t *testing.T) {
	t.Parallel()

	modelMock := new(mocks.Model)
	modelMock.LoadIgnoresReturns([]string{"synced-ignore"}, []string{"synced-ignore/**"}, nil)
	modelMock.CurrentLocalSyncPathsReturns([]string{"keep1", "keep2/nested"}, nil)

	svc := &service{
		cfg:   apiCfg,
		model: modelMock,
	}

	req := httptest.NewRequest(http.MethodGet, "/rest/db/ignores?folder=default", nil)
	rec := httptest.NewRecorder()
	svc.getDBIgnores(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want %d", rec.Code, http.StatusOK)
	}
	var response map[string][]string
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if got := response["localSyncPaths"]; !slices.Equal(got, []string{"keep1", "keep2/nested"}) {
		t.Fatalf("local sync paths %v", got)
	}
	if got := response["ignore"]; !slices.Equal(got, []string{"synced-ignore"}) {
		t.Fatalf("synced ignore patterns %v", got)
	}

	body := bytes.NewBufferString(`{"ignore":["synced-ignore"],"localSyncPaths":["keep1","keep2/nested"]}`)
	req = httptest.NewRequest(http.MethodPost, "/rest/db/ignores?folder=default", body)
	rec = httptest.NewRecorder()
	svc.postDBIgnores(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if gotFolder, gotIgnores := modelMock.SetIgnoresArgsForCall(0); gotFolder != "default" || !slices.Equal(gotIgnores, []string{"synced-ignore"}) {
		t.Fatalf("SetIgnores called with %q and %v", gotFolder, gotIgnores)
	}
	if gotFolder, gotPaths := modelMock.SetLocalSyncPathsArgsForCall(0); gotFolder != "default" || !slices.Equal(gotPaths, []string{"keep1", "keep2/nested"}) {
		t.Fatalf("SetLocalSyncPaths called with %q and %v", gotFolder, gotPaths)
	}
}
