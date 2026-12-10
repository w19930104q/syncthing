// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/syncthing/syncthing/internal/slogutil"
	"github.com/syncthing/syncthing/lib/config"
)

const defaultPollInterval = time.Second

// Applier applies the desired paused state to one folder. Production uses the
// configuration wrapper; tests can substitute a deterministic function.
type Applier func(ctx context.Context, folderID string, paused bool) error

// Option configures a Scheduler.
type Option func(*Scheduler)

// WithClock overrides the clock used for schedule evaluation.
func WithClock(now func() time.Time) Option {
	return func(s *Scheduler) {
		if now != nil {
			s.now = now
		}
	}
}

// WithPollInterval overrides the periodic transition check interval.
func WithPollInterval(interval time.Duration) Option {
	return func(s *Scheduler) {
		if interval > 0 {
			s.pollInterval = interval
		}
	}
}

// WithApplier overrides configuration application.
func WithApplier(applier Applier) Option {
	return func(s *Scheduler) {
		if applier != nil {
			s.applier = applier
		}
	}
}

// Scheduler evaluates per-folder pause schedules and applies transitions by
// changing the folder's Paused configuration. The normal configuration commit
// path then stops or starts the folder through Syncthing's service supervisor,
// which waits for active pull operations to reach a cancellable boundary and
// renames temporary files only after a file is complete.
type Scheduler struct {
	cfg          config.Wrapper
	now          func() time.Time
	pollInterval time.Duration
	applier      Applier

	configChanged chan struct{}

	mu            sync.Mutex
	lastScheduled map[string]bool
	lastSignature string
}

// NewScheduler creates a schedule scheduler.
func NewScheduler(cfg config.Wrapper, options ...Option) *Scheduler {
	s := &Scheduler{
		cfg:           cfg,
		now:           time.Now,
		pollInterval:  defaultPollInterval,
		configChanged: make(chan struct{}, 1),
		lastScheduled: make(map[string]bool),
	}
	s.applier = defaultConfigApplier(cfg)
	for _, option := range options {
		option(s)
	}
	return s
}

// String implements config.Committer and suture service logging.
func (s *Scheduler) String() string {
	return "schedule-scheduler"
}

// CommitConfiguration wakes the scheduler after any configuration commit.
// Schedule signature comparison ignores unrelated manual pause changes.
func (s *Scheduler) CommitConfiguration(_, _ config.Configuration) bool {
	select {
	case s.configChanged <- struct{}{}:
	default:
	}
	return true
}

// Serve runs until ctx is canceled.
func (s *Scheduler) Serve(ctx context.Context) error {
	current := s.cfg.Subscribe(s)
	defer s.cfg.Unsubscribe(s)

	s.reconcile(ctx, current)

	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.tick(ctx)
		case <-s.configChanged:
			s.handleConfigChange(ctx)
		}
	}
}

func (s *Scheduler) tick(ctx context.Context) {
	cfg := s.cfg.RawCopy()
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, folder := range cfg.Folders {
		if !folder.Schedule.Enabled {
			delete(s.lastScheduled, folder.ID)
			continue
		}

		state, err := Evaluate(folder.Schedule, now)
		if err != nil {
			slog.Error("Invalid folder pause schedule", slog.String("folder", folder.ID), slogutil.Error(err))
			continue
		}

		previous, known := s.lastScheduled[folder.ID]
		s.lastScheduled[folder.ID] = state.Paused
		if known && previous == state.Paused {
			// Manual pause/resume changes are left alone until the next
			// scheduled transition.
			continue
		}
		if !known && folder.Paused == state.Paused {
			continue
		}
		if err := s.applyLocked(ctx, folder.ID, state.Paused); err != nil {
			slog.Error("Failed to apply scheduled folder pause state", slog.String("folder", folder.ID), slog.Bool("paused", state.Paused), slogutil.Error(err))
		}
	}
}

func (s *Scheduler) handleConfigChange(ctx context.Context) {
	cfg := s.cfg.RawCopy()
	signature := scheduleSignature(cfg)

	s.mu.Lock()
	changed := signature != s.lastSignature
	s.mu.Unlock()
	if !changed {
		return
	}
	s.reconcile(ctx, cfg)
}

// reconcile immediately enforces the current schedule for all enabled folders.
// It is used at startup and after schedule configuration changes.
func (s *Scheduler) reconcile(ctx context.Context, cfg config.Configuration) {
	now := s.now()
	signature := scheduleSignature(cfg)

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, folder := range cfg.Folders {
		if !folder.Schedule.Enabled {
			delete(s.lastScheduled, folder.ID)
			continue
		}
		state, err := Evaluate(folder.Schedule, now)
		if err != nil {
			slog.Error("Invalid folder pause schedule", slog.String("folder", folder.ID), slogutil.Error(err))
			continue
		}
		s.lastScheduled[folder.ID] = state.Paused
		if folder.Paused == state.Paused {
			continue
		}
		if err := s.applyLocked(ctx, folder.ID, state.Paused); err != nil {
			slog.Error("Failed to apply scheduled folder pause state", slog.String("folder", folder.ID), slog.Bool("paused", state.Paused), slogutil.Error(err))
		}
	}
	s.lastSignature = signature
}

// applyLocked must be called with s.mu held? The applier for production calls
// config.Modify which may take wrapper locks but never calls back into this
// scheduler synchronously in a way that requires s.mu. Keep the lock to make
// state updates coherent; config calls do not acquire this mutex.
func (s *Scheduler) applyLocked(ctx context.Context, folderID string, paused bool) error {
	if s.applier == nil {
		return nil
	}
	slog.Info("Applying scheduled folder pause transition",
		slog.String("folder", folderID), slog.Bool("paused", paused))
	return s.applier(ctx, folderID, paused)
}

func defaultConfigApplier(cfg config.Wrapper) Applier {
	return func(ctx context.Context, folderID string, paused bool) error {
		waiter, err := cfg.Modify(func(c *config.Configuration) {
			for i := range c.Folders {
				if c.Folders[i].ID == folderID {
					c.Folders[i].Paused = paused
					return
				}
			}
		})
		if err != nil {
			return err
		}
		waiter.Wait()
		// Persist the transition promptly. The wrapper also coalesces and
		// saves regular configuration edits, but a scheduled transition should
		// survive a prompt restart.
		return cfg.Save()
	}
}

func scheduleSignature(cfg config.Configuration) string {
	type entry struct {
		ID       string                `json:"id"`
		Schedule config.FolderSchedule `json:"schedule"`
	}
	entries := make([]entry, 0, len(cfg.Folders))
	for _, folder := range cfg.Folders {
		entries = append(entries, entry{ID: folder.ID, Schedule: folder.Schedule})
	}
	bs, err := json.Marshal(entries)
	if err != nil {
		return fmt.Sprintf("%#v", entries)
	}
	return string(bs)
}
