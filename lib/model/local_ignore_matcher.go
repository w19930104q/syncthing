// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package model

import (
	"bytes"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/syncthing/syncthing/internal/slogutil"
	"github.com/syncthing/syncthing/lib/fs"
	"github.com/syncthing/syncthing/lib/ignore"
	"github.com/syncthing/syncthing/lib/ignore/ignoreresult"
)

type folderMatchers struct {
	mut    sync.RWMutex
	synced *ignore.Matcher
	local  *ignore.Matcher
	paths  []string
}

func newFolderMatchers(filesystem fs.Filesystem, localSyncPaths []string) (*folderMatchers, error) {
	matchers := &folderMatchers{
		synced: ignore.New(filesystem),
		local:  ignore.New(filesystem),
	}
	if err := matchers.setLocalSyncPaths(localSyncPaths); err != nil {
		return nil, err
	}
	return matchers, nil
}

func (m *folderMatchers) Match(name string) ignoreresult.R {
	m.mut.RLock()
	defer m.mut.RUnlock()
	if result := m.synced.Match(name); result.IsIgnored() {
		return result
	}
	return m.local.Match(name)
}

func (m *folderMatchers) Load(file string) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	return m.synced.Load(file)
}

func (m *folderMatchers) Hash() string {
	m.mut.RLock()
	defer m.mut.RUnlock()
	return m.synced.Hash() + "\x00" + m.local.Hash()
}

func (m *folderMatchers) Lines() []string {
	m.mut.RLock()
	defer m.mut.RUnlock()
	return m.synced.Lines()
}

func (m *folderMatchers) Patterns() []string {
	m.mut.RLock()
	defer m.mut.RUnlock()
	return m.synced.Patterns()
}

func (m *folderMatchers) setLocalSyncPaths(paths []string) error {
	m.mut.Lock()
	defer m.mut.Unlock()
	m.paths = slices.Clone(paths)
	if len(paths) == 0 {
		return m.local.Parse(bytes.NewReader(nil), "")
	}

	patterns := make([]string, 0, 1+len(paths)*4)
	for _, path := range paths {
		path = filepath.ToSlash(path)
		patterns = append(patterns,
			fmt.Sprintf("!/%s", path),
			fmt.Sprintf("!/%s/**", path),
		)
	}
	// Include patterns are ordered after the broad ignore patterns so that they
	// take precedence as the last matching rule.
	patterns = append(patterns, "*", "**")
	patterns = append(patterns, "!/*")

	return m.local.Parse(strings.NewReader(strings.Join(patterns, "\n")), "")
}

func (m *folderMatchers) localSyncPaths() []string {
	m.mut.RLock()
	defer m.mut.RUnlock()
	return slices.Clone(m.paths)
}

func removeUnselectedLocalPaths(filesystem fs.Filesystem, oldPaths, newPaths []string) error {
	allowed := make(map[string]struct{}, len(newPaths))
	for _, path := range newPaths {
		allowed[filepath.ToSlash(path)] = struct{}{}
	}
	isAllowed := func(path string) bool {
		path = filepath.ToSlash(path)
		_, exact := allowed[path]
		return exact || hasAllowedDescendant(path, allowed)
	}

	removed := make(map[string]struct{})
	var firstErr error
	removePath := func(path string) {
		path = filepath.ToSlash(path)
		if fs.IsInternal(path) {
			return
		}
		if isAllowed(path) {
			return
		}
		if _, ok := removed[path]; ok {
			return
		}
		removed[path] = struct{}{}
		if err := filesystem.RemoveAll(path); err != nil && !fs.IsNotExist(err) && firstErr == nil {
			firstErr = err
			slog.Warn("Failed to remove locally unselected sync path", slogutil.FilePath(path), slogutil.Error(err))
		}
	}

	if len(newPaths) > 0 {
		// Selective sync is enabled. When changing an existing rule set, only
		// its top-level roots need explicit cleanup. The initial enablement
		// instead starts from every existing top-level entry.
		pathsToClean := oldPaths
		if len(oldPaths) == 0 {
			var err error
			pathsToClean, err = filesystem.DirNames(".")
			if err != nil {
				return err
			}
		}
		for _, entry := range pathsToClean {
			entry = filepath.ToSlash(entry)
			if _, ok := allowed[entry]; ok {
				continue
			}
			if !hasAllowedDescendant(entry, allowed) {
				removePath(entry)
				continue
			}
			if err := removeUnselectedChildren(filesystem, entry, allowed); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}

	return firstErr
}

func removeUnselectedChildren(filesystem fs.Filesystem, dir string, allowed map[string]struct{}) error {
	entries, err := filesystem.DirNames(dir)
	if err != nil {
		return err
	}
	var firstErr error
	for _, entry := range entries {
		path := filepath.ToSlash(filepath.Join(dir, entry))
		if fs.IsInternal(path) {
			continue
		}
		if _, ok := allowed[path]; ok {
			continue
		}

		if hasAllowedDescendant(path, allowed) {
			if err := removeUnselectedChildren(filesystem, path, allowed); err != nil && firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := filesystem.RemoveAll(path); err != nil && !fs.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func hasAllowedDescendant(path string, allowed map[string]struct{}) bool {
	for allowedPath := range allowed {
		if fs.IsParent(allowedPath, path) {
			return true
		}
	}
	return false
}
