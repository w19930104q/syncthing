// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package model

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/syncthing/syncthing/internal/db/sqlite"
	"github.com/syncthing/syncthing/lib/config"
	"github.com/syncthing/syncthing/lib/events"
	"github.com/syncthing/syncthing/lib/fs"
	"github.com/syncthing/syncthing/lib/protocol"
)

func TestFolderMatchersLocalSyncPaths(t *testing.T) {
	t.Parallel()

	filesystem := fs.NewFilesystem(fs.FilesystemTypeFake, "local-sync-paths-matcher?nostfolder=true")
	matchers, err := newFolderMatchers(filesystem, []string{"keep/a", "keep/b"})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path    string
		ignored bool
	}{
		{".stignore", true},
		{".stfolder/marker", true},
		{"root.txt", true},
		{"other/file", true},
		{"keep", true},
		{"keep/a", false},
		{"keep/a/file", false},
		{"keep/b", false},
		{"keep/b/file", false},
		{"keep/c", true},
		{"keep/c/file", true},
	}
	for _, tc := range cases {
		if got := matchers.Match(tc.path).IsIgnored(); got != tc.ignored {
			t.Errorf("Match(%q) ignored %v, want %v", tc.path, got, tc.ignored)
		}
	}

	if got, want := matchers.localSyncPaths(), []string{"keep/a", "keep/b"}; !slices.Equal(got, want) {
		t.Errorf("local sync paths %v, want %v", got, want)
	}
}

func TestRemoveUnselectedLocalPathsNested(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	filesystem := fs.NewFilesystem(fs.FilesystemTypeBasic, root)
	must(t, os.MkdirAll(filepath.Join(root, "keep/selected"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "keep/selected/file"), []byte("selected"), 0o644))
	must(t, os.MkdirAll(filepath.Join(root, "keep/unselected"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "keep/unselected/file"), []byte("unselected"), 0o644))

	if err := removeUnselectedLocalPaths(filesystem, nil, []string{"keep/selected"}); err != nil {
		t.Fatal(err)
	}

	if _, err := filesystem.Lstat("keep/unselected"); !fs.IsNotExist(err) {
		t.Fatalf("unselected sibling still exists: %v", err)
	}
	if _, err := filesystem.Lstat("keep/selected/file"); err != nil {
		t.Fatalf("selected nested path removed: %v", err)
	}

	must(t, filesystem.MkdirAll("keep/other-selected", 0o755))
	must(t, fs.WriteFile(filesystem, "keep/other-selected/file", []byte("other"), 0o644))
	if err := removeUnselectedLocalPaths(filesystem, []string{"keep/selected", "keep/other-selected"}, []string{"keep/selected"}); err != nil {
		t.Fatal(err)
	}
	if _, err := filesystem.Lstat("keep/other-selected"); !fs.IsNotExist(err) {
		t.Fatalf("deselected nested path still exists: %v", err)
	}
	if _, err := filesystem.Lstat("keep/selected/file"); err != nil {
		t.Fatalf("selected nested path removed during rule change: %v", err)
	}
}

func TestLocalSyncPaths(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	folderCfg := config.FolderConfiguration{
		ID:                  "default",
		Path:                root,
		FilesystemType:      config.FilesystemTypeBasic,
		Type:                config.FolderTypeSendReceive,
		RescanIntervalS:     3600,
		FSWatcherEnabled:    false,
		FSWatcherDelayS:     10,
		PullerDelayS:        0,
		MarkerName:          config.DefaultMarkerName,
		MaxConcurrentWrites: 16,
		AutoNormalize:       true,
		BlockIndexing:       true,
		XattrFilter: config.XattrFilter{
			Entries:            []config.XattrFilterEntry{},
			MaxSingleEntrySize: 1024,
			MaxTotalSize:       4096,
		},
		CopyRangeMethod: config.CopyRangeMethodStandard,
		BlockPullOrder:  config.BlockPullOrderStandard,
		CaseSensitiveFS: false,
		JunctionsAsDirs: false,
		Devices: []config.FolderDeviceConfiguration{
			{DeviceID: device1},
			{DeviceID: myID},
		},
	}

	cfg := config.New(myID)
	cfg.Options.MinHomeDiskFree = config.Size{}
	cfg.Devices = append(cfg.Devices, config.DeviceConfiguration{DeviceID: device1, Name: "device1"})
	cfg.SetFolder(folderCfg)

	wrapper, cancel := newConfigWrapper(cfg)
	t.Cleanup(cancel)
	if err := os.Mkdir(filepath.Join(root, config.DefaultMarkerName), 0o755); err != nil {
		t.Fatal(err)
	}

	mdb, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mdb.Close() })

	evLogger := events.NewLogger()
	eventCancel, cancelEvents := context.WithCancel(t.Context())
	t.Cleanup(cancelEvents)
	go evLogger.Serve(eventCancel)

	m := NewModel(wrapper, myID, mdb, nil, evLogger, protocol.NewKeyGenerator()).(*model)
	modelCancel, cancelModel := context.WithCancel(t.Context())
	t.Cleanup(cancelModel)
	go m.Serve(modelCancel)
	<-m.started

	for _, path := range []string{
		"keep1/file",
		"keep2/nested/file",
		"large-materials/file",
		"other-materials/file",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(path), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "root.txt"), []byte("root"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.ScanFolder(folderCfg.ID); err != nil {
		t.Fatal(err)
	}

	selected := []string{"keep1", "keep2/nested"}
	if err := m.SetLocalSyncPaths(folderCfg.ID, selected); err != nil {
		t.Fatal(err)
	}

	if got, err := m.CurrentLocalSyncPaths(folderCfg.ID); err != nil || !slices.Equal(got, selected) {
		t.Fatalf("CurrentLocalSyncPaths() = %v, %v; want %v", got, err, selected)
	}
	if _, running := m.folderRunners.Get(folderCfg.ID); !running {
		t.Fatal("local path change should have been applied without restarting the folder")
	}

	for _, path := range []string{"large-materials", "other-materials", "root.txt"} {
		if _, err := os.Lstat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%q still exists after selective sync, stat error: %v", path, err)
		}
	}
	for _, path := range []string{"keep1/file", "keep2/nested/file"} {
		if _, err := os.Lstat(filepath.Join(root, path)); err != nil {
			t.Fatalf("selected path %q disappeared: %v", path, err)
		}
	}

	m.ScanFolder(folderCfg.ID)
	for _, path := range []string{"large-materials/file", "other-materials/file", "root.txt"} {
		file, ok, err := m.CurrentFolderFile(folderCfg.ID, path)
		if err != nil {
			t.Fatal(err)
		}
		if !ok || !file.IsIgnored() {
			t.Fatalf("%q should be marked ignored in the local index", path)
		}
	}
	for _, path := range []string{"keep1/file", "keep2/nested/file"} {
		file, ok, err := m.CurrentFolderFile(folderCfg.ID, path)
		if err != nil {
			t.Fatal(err)
		}
		if !ok || file.IsIgnored() {
			t.Fatalf("%q should remain synchronized in the local index", path)
		}
	}

	// Repeated edits must remove paths that are no longer selected and must
	// not leave their previously synchronized files behind.
	if err := m.SetLocalSyncPaths(folderCfg.ID, []string{"keep2/nested"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "keep1")); !os.IsNotExist(err) {
		t.Fatalf("deselected path keep1 still exists: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "keep2/nested/file")); err != nil {
		t.Fatalf("still-selected path disappeared: %v", err)
	}

	if err := m.SetLocalSyncPaths(folderCfg.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "keep2/nested/file")); err != nil {
		t.Fatalf("disabling selective sync must preserve local files: %v", err)
	}
	if err := m.ScanFolder(folderCfg.ID); err != nil {
		t.Fatal(err)
	}
	if file, ok, err := m.CurrentFolderFile(folderCfg.ID, "keep2/nested/file"); err != nil || !ok || file.IsIgnored() {
		t.Fatalf("file should be synchronized after disabling selective sync: %+v %v", file, err)
	}
	if err := m.SetLocalSyncPaths(folderCfg.ID, []string{"keep2/nested"}); err != nil {
		t.Fatal(err)
	}

	// Adding a previously excluded path back makes it eligible for sync again.
	selected = []string{"keep2/nested", "large-materials"}
	if err := m.SetLocalSyncPaths(folderCfg.ID, selected); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "large-materials"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "large-materials", "file"), []byte("large-materials/file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.ScanFolder(folderCfg.ID); err != nil {
		t.Fatal(err)
	}
	file, ok, err := m.CurrentFolderFile(folderCfg.ID, "large-materials/file")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || file.IsIgnored() {
		t.Fatal("re-selected path should be synchronized after rescan")
	}

	// The regular ignore file remains the synchronized mechanism and takes
	// precedence over a locally selected path.
	if err := m.SetIgnores(folderCfg.ID, []string{"keep1/file"}); err != nil {
		t.Fatal(err)
	}
	if err := m.ScanFolder(folderCfg.ID); err != nil {
		t.Fatal(err)
	}
	file, ok, err = m.CurrentFolderFile(folderCfg.ID, "keep1/file")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || !file.IsIgnored() {
		t.Fatal("synchronized .stignore rules should still apply")
	}
}
