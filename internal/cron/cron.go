// Package cron implements a pure-Go 5-field cron expression parser, atomic
// JSON job store, and thread-safe scheduler.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule represents a parsed 5-field cron expression:
// minute (0-59), hour (0-23), day-of-month (1-31), month (1-12), day-of-week (0-6, 0=Sunday, 7=Sunday).
type Schedule struct {
	expr    string
	minutes [60]bool
	hours   [24]bool
	dom     [32]bool // 1..31
	months  [13]bool // 1..12
	dow     [7]bool  // 0..6 (Sunday=0)
	domAny  bool
	dowAny  bool
}

// String returns the original cron expression string.
func (s *Schedule) String() string {
	if s == nil {
		return ""
	}
	return s.expr
}

// ParseSchedule parses a standard 5-field cron expression.
// Supported syntax per field: *, single integers, ranges (a-b), steps (*/n, a-b/n, a/n),
// and comma-separated lists.
func ParseSchedule(expr string) (*Schedule, error) {
	trimmed := strings.TrimSpace(expr)
	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron: expected 5 fields, got %d in %q", len(fields), expr)
	}

	s := &Schedule{
		expr:   trimmed,
		domAny: strings.TrimSpace(fields[2]) == "*",
		dowAny: strings.TrimSpace(fields[4]) == "*",
	}

	if err := parseField(fields[0], 0, 59, false, s.minutes[:]); err != nil {
		return nil, fmt.Errorf("cron minute field %q: %w", fields[0], err)
	}
	if err := parseField(fields[1], 0, 23, false, s.hours[:]); err != nil {
		return nil, fmt.Errorf("cron hour field %q: %w", fields[1], err)
	}
	if err := parseField(fields[2], 1, 31, false, s.dom[:]); err != nil {
		return nil, fmt.Errorf("cron day-of-month field %q: %w", fields[2], err)
	}
	if err := parseField(fields[3], 1, 12, false, s.months[:]); err != nil {
		return nil, fmt.Errorf("cron month field %q: %w", fields[3], err)
	}
	var dowRaw [8]bool
	if err := parseField(fields[4], 0, 7, true, dowRaw[:]); err != nil {
		return nil, fmt.Errorf("cron day-of-week field %q: %w", fields[4], err)
	}
	for i := 0; i < 7; i++ {
		s.dow[i] = dowRaw[i]
	}
	if dowRaw[7] {
		s.dow[0] = true
	}

	return s, nil
}

func parseField(field string, minVal, maxVal int, isDOW bool, dst []bool) error {
	parts := strings.Split(field, ",")
	if len(parts) == 0 {
		return fmt.Errorf("empty field")
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("empty list element")
		}
		step := 1
		rangeExpr := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangeExpr = part[:idx]
			stepStr := part[idx+1:]
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return fmt.Errorf("invalid step %q", stepStr)
			}
			step = n
		}

		start, end := minVal, maxVal
		if rangeExpr != "*" {
			if idx := strings.IndexByte(rangeExpr, '-'); idx >= 0 {
				a, err := strconv.Atoi(rangeExpr[:idx])
				if err != nil {
					return fmt.Errorf("invalid range start in %q", rangeExpr)
				}
				b, err := strconv.Atoi(rangeExpr[idx+1:])
				if err != nil {
					return fmt.Errorf("invalid range end in %q", rangeExpr)
				}
				if a < minVal || b > maxVal || a > b {
					return fmt.Errorf("range %q out of bounds [%d,%d]", rangeExpr, minVal, maxVal)
				}
				start, end = a, b
			} else {
				v, err := strconv.Atoi(rangeExpr)
				if err != nil {
					return fmt.Errorf("invalid value %q", rangeExpr)
				}
				if v < minVal || v > maxVal {
					return fmt.Errorf("value %d out of bounds [%d,%d]", v, minVal, maxVal)
				}
				start = v
				if strings.ContainsRune(part, '/') {
					end = maxVal
				} else {
					end = v
				}
			}
		}

		_ = isDOW
		for v := start; v <= end; v += step {
			dst[v] = true
		}
	}
	return nil
}

// Next returns the next activation time strictly after after, in after's location.
// It searches up to 4 years forward (covering leap years). Returns the zero Time
// if no match exists within that window.
func (s *Schedule) Next(after time.Time) time.Time {
	if s == nil {
		return time.Time{}
	}
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(4, 0, 0)

	for !t.After(limit) {
		if !s.months[int(t.Month())] {
			// Advance to the start of next month.
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !s.dayMatches(t) {
			// Advance to the start of next day.
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !s.hours[t.Hour()] {
			// Advance to the start of next hour.
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if !s.minutes[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// dayMatches implements standard Vixie cron semantics: if both DOM and DOW are
// restricted (not '*'), a date matches if either matches.
func (s *Schedule) dayMatches(t time.Time) bool {
	domMatch := s.dom[t.Day()]
	dowMatch := s.dow[int(t.Weekday())]
	switch {
	case s.domAny && s.dowAny:
		return true
	case s.domAny:
		return dowMatch
	case s.dowAny:
		return domMatch
	default:
		return domMatch || dowMatch
	}
}
