package schedule

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

const (
	StartTolerance      = 10 * time.Minute
	EarlyStartTolerance = time.Minute
)

const (
	searchDays         = 3660
	starBit     uint64 = 1 << 63
	offsetProbe        = 12 * time.Hour
	hourMask    uint64 = 1<<24 - 1
	minuteMask  uint64 = 1<<60 - 1
)

type Schedule struct {
	minutes     uint64
	hours       uint64
	daysOfMonth uint64
	months      uint64
	weekdays    uint64
	location    *time.Location
}

func Parse(expression string, location *time.Location) (*Schedule, error) {
	if location == nil {
		return nil, errors.New("schedule needs a timezone")
	}
	if strings.Contains(expression, "TZ=") {
		return nil, fmt.Errorf("schedule %q must not set its own timezone", expression)
	}
	parsed, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(expression)
	if err != nil {
		return nil, fmt.Errorf("parse schedule %q: %w", expression, err)
	}
	fields, ok := parsed.(*cron.SpecSchedule)
	if !ok {
		return nil, fmt.Errorf("schedule %q is not a five-field expression", expression)
	}
	s := &Schedule{
		minutes:     fields.Minute,
		hours:       fields.Hour,
		daysOfMonth: fields.Dom,
		months:      fields.Month,
		weekdays:    fields.Dow,
		location:    location,
	}
	if _, fires := s.Next(time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)); !fires {
		return nil, fmt.Errorf("schedule %q never runs", expression)
	}
	return s, nil
}

func (s *Schedule) RunTime(start time.Time) time.Time {
	if run, ok := s.LastAtOrBefore(start); ok && start.Sub(run) <= StartTolerance {
		return run
	}
	if run, ok := s.Next(start); ok && run.Sub(start) <= EarlyStartTolerance {
		return run
	}
	return start.Truncate(time.Second)
}

func (s *Schedule) RoundUp(t time.Time) time.Time {
	if run, ok := s.Next(t.Add(-time.Nanosecond)); ok {
		return run
	}
	return t
}

func (s *Schedule) Next(after time.Time) (time.Time, bool) {
	return s.search(after, 1,
		func(run time.Time) bool { return run.After(after) },
		func(run, best time.Time) bool { return run.Before(best) })
}

func (s *Schedule) LastAtOrBefore(t time.Time) (time.Time, bool) {
	return s.search(t, -1,
		func(run time.Time) bool { return !run.After(t) },
		func(run, best time.Time) bool { return run.After(best) })
}

func (s *Schedule) search(
	pivot time.Time,
	step int,
	qualifies func(run time.Time) bool,
	closer func(run, best time.Time) bool,
) (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	year, month, dayOfMonth := pivot.In(s.location).Date()
	day := time.Date(year, month, dayOfMonth-2*step, 0, 0, 0, 0, time.UTC)
	best := time.Time{}
	daysSinceFound := 0
	for range searchDays {
		for _, run := range s.runsOn(day) {
			if qualifies(run) && (best.IsZero() || closer(run, best)) {
				best = run
			}
		}
		if !best.IsZero() {
			if daysSinceFound == 1 {
				break
			}
			daysSinceFound++
		}
		day = day.AddDate(0, 0, step)
	}
	return best, !best.IsZero()
}

func (s *Schedule) runsOn(calendarDay time.Time) []time.Time {
	if !s.matchesDay(calendarDay) {
		return nil
	}
	offsets := s.offsetsAround(calendarDay)
	runs := []time.Time{}
	for hours := s.hours & hourMask; hours != 0; hours &= hours - 1 {
		hour := time.Duration(bits.TrailingZeros64(hours)) * time.Hour
		for minutes := s.minutes & minuteMask; minutes != 0; minutes &= minutes - 1 {
			wallClock := calendarDay.Add(hour + time.Duration(bits.TrailingZeros64(minutes))*time.Minute)
			for _, offset := range offsets {
				if run := wallClock.Add(-offset); s.offsetAt(run) == offset {
					runs = append(runs, run.In(s.location))
				}
			}
		}
	}
	return runs
}

func (s *Schedule) matchesDay(calendarDay time.Time) bool {
	if !contains(s.months, int(calendarDay.Month())) {
		return false
	}
	dayOfMonth := contains(s.daysOfMonth, calendarDay.Day())
	weekday := contains(s.weekdays, int(calendarDay.Weekday()))
	if s.daysOfMonth&starBit != 0 || s.weekdays&starBit != 0 {
		return dayOfMonth && weekday
	}
	return dayOfMonth || weekday
}

func (s *Schedule) offsetsAround(calendarDay time.Time) []time.Duration {
	offsets := []time.Duration{}
	for probe := -2 * offsetProbe; probe <= 4*offsetProbe; probe += offsetProbe {
		if offset := s.offsetAt(calendarDay.Add(probe)); !slices.Contains(offsets, offset) {
			offsets = append(offsets, offset)
		}
	}
	return offsets
}

func (s *Schedule) offsetAt(t time.Time) time.Duration {
	_, seconds := t.In(s.location).Zone()
	return time.Duration(seconds) * time.Second
}

func contains(bits uint64, value int) bool {
	return bits&(1<<value) != 0
}
