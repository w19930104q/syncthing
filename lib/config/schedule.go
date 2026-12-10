// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Schedule day tokens use the short English weekday names in the canonical
// configuration representation. The parser also accepts full English names,
// numeric Go weekdays (Sunday = 0), ranges and common Chinese names.
const (
	ScheduleDaySunday    = "sun"
	ScheduleDayMonday    = "mon"
	ScheduleDayTuesday   = "tue"
	ScheduleDayWednesday = "wed"
	ScheduleDayThursday  = "thu"
	ScheduleDayFriday    = "fri"
	ScheduleDaySaturday  = "sat"
)

// ScheduleDays is a list of weekday tokens. It accepts both the canonical
// string representation and JSON arrays containing numeric time.Weekday values.
type ScheduleDays []string

// UnmarshalJSON implements flexible input for schedule day lists.
func (d *ScheduleDays) UnmarshalJSON(data []byte) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}

	switch v := value.(type) {
	case string:
		days, err := ParseScheduleDays(v)
		if err != nil {
			return err
		}
		*d = days
	case []any:
		days := make(ScheduleDays, 0, len(v))
		for _, item := range v {
			switch day := item.(type) {
			case string:
				parsed, err := ParseScheduleDays(day)
				if err != nil {
					return err
				}
				days = append(days, parsed...)
			case float64:
				weekday := time.Weekday(int(day))
				if day != float64(weekday) || weekday < time.Sunday || weekday > time.Saturday {
					return fmt.Errorf("invalid schedule weekday %g", day)
				}
				days = append(days, canonicalScheduleDay(weekday))
			default:
				return fmt.Errorf("invalid schedule weekday %#v", item)
			}
		}
		*d = NormalizeScheduleDays(days)
	default:
		return fmt.Errorf("invalid schedule days value %#v", value)
	}
	return nil
}

// ScheduleWindow is one recurring pause interval. Start and End are local
// clock times in 24-hour HH:MM form. An end earlier than or equal to Start
// denotes an interval that crosses midnight. End may be 24:00 to mean midnight
// at the end of the start day.
type ScheduleWindow struct {
	Days     ScheduleDays `json:"days" xml:"day"`
	Weekdays ScheduleDays `json:"weekdays,omitempty" xml:"weekday,omitempty"`

	Start     string `json:"start" xml:"start"`
	StartTime string `json:"startTime,omitempty" xml:"startTime,omitempty"`
	End       string `json:"end" xml:"end"`
	EndTime   string `json:"endTime,omitempty" xml:"endTime,omitempty"`
}

// FolderSchedule configures automatic folder pause transitions. Windows are
// pause windows: while a window is active the folder is paused, and outside
// all windows the scheduler resumes a schedule-managed folder.
type FolderSchedule struct {
	Enabled  bool             `json:"enabled" xml:"enabled"`
	Timezone string           `json:"timezone,omitempty" xml:"timezone,omitempty"`
	Windows  []ScheduleWindow `json:"windows,omitempty" xml:"window"`

	// Simple one-window form accepted for convenience and compatibility.
	Weekdays  ScheduleDays `json:"weekdays,omitempty" xml:"weekdays,omitempty"`
	Start     string       `json:"start,omitempty" xml:"start,omitempty"`
	StartTime string       `json:"startTime,omitempty" xml:"startTime,omitempty"`
	End       string       `json:"end,omitempty" xml:"end,omitempty"`
	EndTime   string       `json:"endTime,omitempty" xml:"endTime,omitempty"`
}

// Copy returns a deep copy of the schedule.
func (s FolderSchedule) Copy() FolderSchedule {
	c := s
	c.Windows = make([]ScheduleWindow, len(s.Windows))
	for i, w := range s.Windows {
		c.Windows[i] = w
		c.Windows[i].Days = append(ScheduleDays(nil), w.Days...)
		c.Windows[i].Weekdays = append(ScheduleDays(nil), w.Weekdays...)
	}
	c.Weekdays = append(ScheduleDays(nil), s.Weekdays...)
	return c
}

// Normalize validates the schedule and converts all accepted input forms to
// the canonical Windows representation. It is called while preparing config
// changes and loaded configuration.
func (s *FolderSchedule) Normalize() error {
	if s == nil {
		return nil
	}

	if _, err := ScheduleLocation(s.Timezone); err != nil {
		return err
	}

	windows := make([]ScheduleWindow, 0, len(s.Windows)+1)
	for i := range s.Windows {
		w := s.Windows[i]
		if err := w.Normalize(); err != nil {
			return fmt.Errorf("schedule window %d: %w", i+1, err)
		}
		windows = append(windows, w)
	}

	simpleDays := append(ScheduleDays(nil), s.Weekdays...)
	simpleStart := firstScheduleClock(s.Start, s.StartTime)
	simpleEnd := firstScheduleClock(s.End, s.EndTime)
	if len(simpleDays) > 0 || simpleStart != "" || simpleEnd != "" {
		w := ScheduleWindow{
			Days:  append(ScheduleDays(nil), simpleDays...),
			Start: simpleStart,
			End:   simpleEnd,
		}
		if err := w.Normalize(); err != nil {
			return fmt.Errorf("simple schedule: %w", err)
		}
		windows = append(windows, w)
	}

	if s.Enabled && len(windows) == 0 {
		return errors.New("schedule is enabled but no weekdays and time range are configured")
	}
	for i := range windows {
		if err := windows[i].Validate(); err != nil {
			return fmt.Errorf("schedule window %d: %w", i+1, err)
		}
	}

	s.Windows = windows
	s.Weekdays = nil
	s.Start = ""
	s.StartTime = ""
	s.End = ""
	s.EndTime = ""
	return nil
}

// Normalize validates and canonicalizes one window.
func (w *ScheduleWindow) Normalize() error {
	days := append(ScheduleDays(nil), w.Days...)
	days = append(days, w.Weekdays...)
	normalizedDays, err := normalizeScheduleDayList(days)
	if err != nil {
		return err
	}
	w.Days = normalizedDays
	w.Weekdays = nil

	w.Start = firstScheduleClock(w.Start, w.StartTime)
	w.StartTime = ""
	w.End = firstScheduleClock(w.End, w.EndTime)
	w.EndTime = ""

	startMin, err := ParseScheduleClock(w.Start)
	if err != nil {
		return fmt.Errorf("start time: %w", err)
	}
	endMin, err := ParseScheduleClock(w.End)
	if err != nil {
		return fmt.Errorf("end time: %w", err)
	}
	w.Start = FormatScheduleClock(startMin)
	w.End = FormatScheduleClock(endMin)
	return nil
}

// Validate checks a normalized window.
func (w ScheduleWindow) Validate() error {
	if len(w.Days) == 0 {
		return errors.New("at least one weekday is required")
	}
	for _, day := range w.Days {
		if !validCanonicalScheduleDay(day) {
			return fmt.Errorf("unknown weekday %q", day)
		}
	}
	start, err := ParseScheduleClock(w.Start)
	if err != nil {
		return fmt.Errorf("start time: %w", err)
	}
	end, err := ParseScheduleClock(w.End)
	if err != nil {
		return fmt.Errorf("end time: %w", err)
	}
	if start == end {
		return errors.New("start and end times must differ")
	}
	return nil
}

// ScheduleLocation returns the location used by a schedule. An empty timezone
// means the process local timezone.
func ScheduleLocation(name string) (*time.Location, error) {
	if strings.TrimSpace(name) == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(strings.TrimSpace(name))
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", name, err)
	}
	return loc, nil
}

// ParseScheduleClock parses HH:MM or HH:MM:SS. Hour 24 is accepted only for
// 24:00 and represents midnight at the end of the day.
func ParseScheduleClock(value string) (int, error) {
	value = strings.TrimSpace(value)
	parts := strings.Split(value, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return 0, fmt.Errorf("invalid time %q, expected HH:MM", value)
	}
	var hour, minute int
	if _, err := fmt.Sscanf(parts[0], "%d", &hour); err != nil {
		return 0, fmt.Errorf("invalid hour in %q", value)
	}
	if _, err := fmt.Sscanf(parts[1], "%d", &minute); err != nil {
		return 0, fmt.Errorf("invalid minute in %q", value)
	}
	if len(parts) == 3 {
		var second int
		if _, err := fmt.Sscanf(parts[2], "%d", &second); err != nil || second != 0 {
			return 0, fmt.Errorf("invalid seconds in %q; only HH:MM is supported", value)
		}
	}
	if minute < 0 || minute > 59 {
		return 0, fmt.Errorf("minute out of range in %q", value)
	}
	if hour < 0 || hour > 24 || (hour == 24 && minute != 0) {
		return 0, fmt.Errorf("hour out of range in %q", value)
	}
	return hour*60 + minute, nil
}

// FormatScheduleClock formats minutes since midnight. 1440 is represented as
// 24:00.
func FormatScheduleClock(minutes int) string {
	if minutes == 1440 {
		return "24:00"
	}
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

// ParseScheduleDays parses a comma-, whitespace- or range-separated day list.
func ParseScheduleDays(value string) (ScheduleDays, error) {
	var days ScheduleDays
	for _, part := range strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || r == ' ' || r == '\t' || r == '\n'
	}) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if expanded, ok := expandScheduleDayRange(part); ok {
			days = append(days, expanded...)
			continue
		}
		if expanded, ok := expandScheduleCollectiveDay(part); ok {
			days = append(days, expanded...)
			continue
		}
		day, err := parseScheduleDayToken(part)
		if err != nil {
			return nil, err
		}
		days = append(days, canonicalScheduleDay(day))
	}
	return NormalizeScheduleDays(days), nil
}

func expandScheduleCollectiveDay(token string) ([]string, bool) {
	key := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(token), " ", ""))
	var weekdays []time.Weekday
	switch key {
	case "workday", "workdays", "weekday", "weekdays", "workweek", "workweekdays", "工作日", "平日", "周一至周五", "星期一至星期五":
		weekdays = []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday}
	case "weekend", "weekends", "weekendsonly", "周末", "週末", "周六周日", "星期六星期日":
		weekdays = []time.Weekday{time.Saturday, time.Sunday}
	case "daily", "everyday", "everydayall", "alldays", "allweek", "每天", "每日", "天天", "每一天", "全周":
		weekdays = []time.Weekday{time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday}
	default:
		return nil, false
	}
	out := make(ScheduleDays, 0, len(weekdays))
	for _, weekday := range weekdays {
		out = append(out, canonicalScheduleDay(weekday))
	}
	return NormalizeScheduleDays(out), true
}

// NormalizeScheduleDays removes duplicates and returns days in Sunday-first
// weekly order.
func NormalizeScheduleDays(days ScheduleDays) ScheduleDays {
	seen := make(map[time.Weekday]bool, len(days))
	for _, day := range days {
		if wd, ok := canonicalWeekday(day); ok {
			seen[wd] = true
		}
	}
	out := make(ScheduleDays, 0, len(seen))
	for wd := time.Sunday; wd <= time.Saturday; wd++ {
		if seen[wd] {
			out = append(out, canonicalScheduleDay(wd))
		}
	}
	return out
}

// normalizeScheduleDayList accepts canonical tokens as well as full names,
// collective names and ranges supplied as structured string values.
func normalizeScheduleDayList(days ScheduleDays) (ScheduleDays, error) {
	var parsed ScheduleDays
	for _, day := range days {
		day = strings.TrimSpace(day)
		if day == "" {
			continue
		}
		if expanded, ok := expandScheduleDayRange(day); ok {
			parsed = append(parsed, expanded...)
			continue
		}
		if expanded, ok := expandScheduleCollectiveDay(day); ok {
			parsed = append(parsed, expanded...)
			continue
		}
		wd, err := parseScheduleDayToken(day)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, canonicalScheduleDay(wd))
	}
	return NormalizeScheduleDays(parsed), nil
}

func expandScheduleDayRange(token string) ([]string, bool) {
	separators := []string{"-", "~", "—", "–", "至", "到"}
	for _, sep := range separators {
		if !strings.Contains(token, sep) {
			continue
		}
		parts := strings.SplitN(token, sep, 2)
		start, err1 := parseScheduleDayToken(parts[0])
		end, err2 := parseScheduleDayToken(parts[1])
		if err1 != nil || err2 != nil {
			return nil, false
		}
		var out []string
		for wd := start; ; wd = (wd + 1) % 7 {
			out = append(out, canonicalScheduleDay(wd))
			if wd == end {
				break
			}
		}
		return NormalizeScheduleDays(out), true
	}
	return nil, false
}

func parseScheduleDayToken(token string) (time.Weekday, error) {
	key := strings.ToLower(strings.TrimSpace(token))
	key = strings.ReplaceAll(key, " ", "")
	aliases := map[string]time.Weekday{
		"0": time.Sunday, "7": time.Sunday,
		"sun": time.Sunday, "sunday": time.Sunday, "sunny": time.Sunday,
		"周日": time.Sunday, "星期天": time.Sunday, "星期日": time.Sunday, "礼拜日": time.Sunday, "礼拜天": time.Sunday, "週日": time.Sunday, "週天": time.Sunday,
		"1":   time.Monday,
		"mon": time.Monday, "monday": time.Monday,
		"周一": time.Monday, "星期一": time.Monday, "礼拜一": time.Monday, "禮拜一": time.Monday, "週一": time.Monday,
		"2":   time.Tuesday,
		"tue": time.Tuesday, "tues": time.Tuesday, "tuesday": time.Tuesday,
		"周二": time.Tuesday, "星期二": time.Tuesday, "礼拜二": time.Tuesday, "禮拜二": time.Tuesday, "週二": time.Tuesday,
		"3":   time.Wednesday,
		"wed": time.Wednesday, "wednesday": time.Wednesday,
		"周三": time.Wednesday, "星期三": time.Wednesday, "礼拜三": time.Wednesday, "禮拜三": time.Wednesday, "週三": time.Wednesday,
		"4":   time.Thursday,
		"thu": time.Thursday, "thur": time.Thursday, "thurs": time.Thursday, "thursday": time.Thursday,
		"周四": time.Thursday, "星期四": time.Thursday, "礼拜四": time.Thursday, "禮拜四": time.Thursday, "週四": time.Thursday,
		"5":   time.Friday,
		"fri": time.Friday, "friday": time.Friday,
		"周五": time.Friday, "星期五": time.Friday, "礼拜五": time.Friday, "禮拜五": time.Friday, "週五": time.Friday,
		"6":   time.Saturday,
		"sat": time.Saturday, "saturday": time.Saturday,
		"周六": time.Saturday, "星期六": time.Saturday, "礼拜六": time.Saturday, "禮拜六": time.Saturday, "週六": time.Saturday,
		"workday": time.Monday, "workdays": time.Monday, "weekday": time.Monday, "weekdays": time.Monday, "工作日": time.Monday, "平日": time.Monday,
		"weekend": time.Saturday, "weekends": time.Saturday, "周末": time.Saturday, "週末": time.Saturday,
		"daily": time.Sunday, "everyday": time.Sunday, "everydayall": time.Sunday, "每天": time.Sunday, "每日": time.Sunday, "天天": time.Sunday,
	}
	if wd, ok := aliases[key]; ok {
		if key == "workday" || key == "workdays" || key == "weekday" || key == "weekdays" || key == "工作日" || key == "平日" {
			// Callers of this helper expect one day; range expansion handles
			// collective tokens below. Keep this mapping unreachable for
			// collective tokens by handling them in ParseScheduleDays.
			return time.Monday, nil
		}
		if key == "weekend" || key == "weekends" || key == "周末" || key == "週末" {
			return time.Saturday, nil
		}
		if key == "daily" || key == "everyday" || key == "每天" || key == "每日" || key == "天天" {
			return time.Sunday, nil
		}
		return wd, nil
	}
	return 0, fmt.Errorf("unknown weekday %q", token)
}

func canonicalWeekday(day string) (time.Weekday, bool) {
	switch day {
	case ScheduleDaySunday:
		return time.Sunday, true
	case ScheduleDayMonday:
		return time.Monday, true
	case ScheduleDayTuesday:
		return time.Tuesday, true
	case ScheduleDayWednesday:
		return time.Wednesday, true
	case ScheduleDayThursday:
		return time.Thursday, true
	case ScheduleDayFriday:
		return time.Friday, true
	case ScheduleDaySaturday:
		return time.Saturday, true
	default:
		return 0, false
	}
}

func validCanonicalScheduleDay(day string) bool {
	_, ok := canonicalWeekday(day)
	return ok
}

func canonicalScheduleDay(wd time.Weekday) string {
	switch wd {
	case time.Sunday:
		return ScheduleDaySunday
	case time.Monday:
		return ScheduleDayMonday
	case time.Tuesday:
		return ScheduleDayTuesday
	case time.Wednesday:
		return ScheduleDayWednesday
	case time.Thursday:
		return ScheduleDayThursday
	case time.Friday:
		return ScheduleDayFriday
	case time.Saturday:
		return ScheduleDaySaturday
	default:
		return ScheduleDaySunday
	}
}

func firstScheduleClock(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
