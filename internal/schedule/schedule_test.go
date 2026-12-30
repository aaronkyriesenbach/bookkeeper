package schedule_test

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"

	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
)

func loadZone(t *testing.T, name string) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return location
}

func parse(t *testing.T, expression string, location *time.Location) *schedule.Schedule {
	t.Helper()
	parsed, err := schedule.Parse(expression, location)
	if err != nil {
		t.Fatalf("parse %q: %v", expression, err)
	}
	return parsed
}

func instant(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse time %q: %v", value, err)
	}
	return parsed
}

func TestParseRejects(t *testing.T) {
	for _, expression := range []string{
		"",
		"* * * *",
		"* * * * * *",
		"@daily",
		"@every 1h",
		"TZ=UTC 0 * * * *",
		"CRON_TZ=UTC 0 * * * *",
		"TZ=UTC",
		"60 * * * *",
		"*/0 * * * *",
		"0 0 30 2 *",
		"0 0 31 4,6 *",
		", * * * *",
	} {
		if _, err := schedule.Parse(expression, time.UTC); err == nil {
			t.Errorf("Parse(%q) succeeded, want error", expression)
		}
	}
	if _, err := schedule.Parse("0 * * * *", nil); err == nil {
		t.Error("Parse with nil location succeeded, want error")
	}
}

func TestRunTime(t *testing.T) {
	sixHourly := parse(t, "0 */6 * * *", time.UTC)
	cases := []struct {
		start string
		want  string
	}{
		{"2026-01-01T06:00:00Z", "2026-01-01T06:00:00Z"},
		{"2026-01-01T06:00:00.5Z", "2026-01-01T06:00:00Z"},
		{"2026-01-01T06:09:59Z", "2026-01-01T06:00:00Z"},
		{"2026-01-01T06:10:00Z", "2026-01-01T06:00:00Z"},
		{"2026-01-01T06:10:00.000000001Z", "2026-01-01T06:10:00Z"},
		{"2026-01-01T06:11:00Z", "2026-01-01T06:11:00Z"},
		{"2026-01-01T05:59:59.9Z", "2026-01-01T06:00:00Z"},
		{"2026-01-01T05:59:00Z", "2026-01-01T06:00:00Z"},
		{"2026-01-01T05:58:59.999999999Z", "2026-01-01T05:58:59Z"},
		{"2026-01-01T03:00:00Z", "2026-01-01T03:00:00Z"},
	}
	for _, test := range cases {
		got := sixHourly.RunTime(instant(t, test.start))
		if !got.Equal(instant(t, test.want)) {
			t.Errorf("RunTime(%s) = %s, want %s", test.start, got.Format(time.RFC3339Nano), test.want)
		}
	}
	everyFiveMinutes := parse(t, "*/5 * * * *", time.UTC)
	got := everyFiveMinutes.RunTime(instant(t, "2026-01-01T06:09:00Z"))
	if !got.Equal(instant(t, "2026-01-01T06:05:00Z")) {
		t.Errorf("dense RunTime = %s, want the latest scheduled time", got)
	}
}

func TestNilSchedule(t *testing.T) {
	var absent *schedule.Schedule
	start := instant(t, "2026-01-01T06:03:07.25Z")
	if got := absent.RunTime(start); !got.Equal(instant(t, "2026-01-01T06:03:07Z")) {
		t.Errorf("RunTime = %s", got)
	}
	if got := absent.RoundUp(start); !got.Equal(start) {
		t.Errorf("RoundUp = %s", got)
	}
	if _, ok := absent.Next(start); ok {
		t.Error("Next reported a run")
	}
	if _, ok := absent.LastAtOrBefore(start); ok {
		t.Error("LastAtOrBefore reported a run")
	}
}

func TestRoundUpNextAndLast(t *testing.T) {
	kathmandu := loadZone(t, "Asia/Kathmandu")
	cases := []struct {
		name       string
		expression string
		location   *time.Location
		at         string
		roundUp    string
		next       string
		last       string
	}{
		{"on a run", "0 */6 * * *", time.UTC, "2026-03-01T12:00:00Z", "2026-03-01T12:00:00Z", "2026-03-01T18:00:00Z", "2026-03-01T12:00:00Z"},
		{"just after", "0 */6 * * *", time.UTC, "2026-03-01T12:00:00.000000001Z", "2026-03-01T18:00:00Z", "2026-03-01T18:00:00Z", "2026-03-01T12:00:00Z"},
		{"just before", "0 */6 * * *", time.UTC, "2026-03-01T11:59:59.999999999Z", "2026-03-01T12:00:00Z", "2026-03-01T12:00:00Z", "2026-03-01T06:00:00Z"},
		{"weekly", "0 0 * * 0", time.UTC, "2026-03-04T00:00:00Z", "2026-03-08T00:00:00Z", "2026-03-08T00:00:00Z", "2026-03-01T00:00:00Z"},
		{"month boundary", "0 0 1 * *", time.UTC, "2026-12-15T00:00:00Z", "2027-01-01T00:00:00Z", "2027-01-01T00:00:00Z", "2026-12-01T00:00:00Z"},
		{"leap day", "0 0 29 2 *", time.UTC, "2026-03-01T00:00:00Z", "2028-02-29T00:00:00Z", "2028-02-29T00:00:00Z", "2024-02-29T00:00:00Z"},
		{"day of month or weekday", "0 0 15 * 1", time.UTC, "2026-03-10T00:00:00Z", "2026-03-15T00:00:00Z", "2026-03-15T00:00:00Z", "2026-03-09T00:00:00Z"},
		{"leap day across a century without one", "0 0 29 2 *", time.UTC, "2099-06-01T00:00:00Z", "2104-02-29T00:00:00Z", "2104-02-29T00:00:00Z", "2096-02-29T00:00:00Z"},
		{"yearly", "0 0 1 1 *", time.UTC, "2026-06-01T00:00:00Z", "2027-01-01T00:00:00Z", "2027-01-01T00:00:00Z", "2026-01-01T00:00:00Z"},
		{"offset zone", "0 9 * * *", kathmandu, "2026-03-01T00:00:00Z", "2026-03-01T03:15:00Z", "2026-03-01T03:15:00Z", "2026-02-28T03:15:00Z"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			s := parse(t, test.expression, test.location)
			at := instant(t, test.at)
			if got := s.RoundUp(at); !got.Equal(instant(t, test.roundUp)) {
				t.Errorf("RoundUp = %s, want %s", got.UTC(), test.roundUp)
			}
			if got, ok := s.Next(at); !ok || !got.Equal(instant(t, test.next)) {
				t.Errorf("Next = %s, want %s", got.UTC(), test.next)
			}
			if got, ok := s.LastAtOrBefore(at); !ok || !got.Equal(instant(t, test.last)) {
				t.Errorf("LastAtOrBefore = %s, want %s", got.UTC(), test.last)
			}
		})
	}
}

func runsBetween(t *testing.T, s *schedule.Schedule, from, to string) []string {
	t.Helper()
	runs := []string{}
	at := instant(t, from)
	end := instant(t, to)
	for range 1000 {
		next, ok := s.Next(at)
		if !ok || next.After(end) {
			return runs
		}
		runs = append(runs, next.UTC().Format(time.RFC3339))
		at = next
	}
	t.Fatalf("Next did not pass %s after %d runs", to, len(runs))
	return nil
}

func TestDaylightSaving(t *testing.T) {
	cases := []struct {
		name       string
		zone       string
		expression string
		from       string
		to         string
		want       []string
	}{
		{
			"spring forward skips a time that does not exist", "America/New_York", "30 2 * * *",
			"2026-03-07T00:00:00Z", "2026-03-10T00:00:00Z",
			[]string{"2026-03-07T07:30:00Z", "2026-03-09T06:30:00Z"},
		},
		{
			"fall back runs both occurrences", "America/New_York", "30 1 * * *",
			"2026-10-31T12:00:00Z", "2026-11-02T12:00:00Z",
			[]string{"2026-11-01T05:30:00Z", "2026-11-01T06:30:00Z", "2026-11-02T06:30:00Z"},
		},
		{
			"daily runs are 23 hours apart over spring forward", "America/New_York", "0 0 * * *",
			"2026-03-08T00:00:00Z", "2026-03-10T00:00:00Z",
			[]string{"2026-03-08T05:00:00Z", "2026-03-09T04:00:00Z"},
		},
		{
			"hourly through fall back", "Europe/London", "0 * * * *",
			"2026-10-24T23:00:00Z", "2026-10-25T03:00:00Z",
			[]string{"2026-10-25T00:00:00Z", "2026-10-25T01:00:00Z", "2026-10-25T02:00:00Z", "2026-10-25T03:00:00Z"},
		},
		{
			"midnight that does not exist", "America/Havana", "0 0 * * *",
			"2026-03-07T06:00:00Z", "2026-03-10T00:00:00Z",
			[]string{"2026-03-09T04:00:00Z"},
		},
		{
			"skipped calendar day", "Pacific/Apia", "0 12 * * *",
			"2011-12-29T00:00:00Z", "2012-01-01T00:00:00Z",
			[]string{"2011-12-29T22:00:00Z", "2011-12-30T22:00:00Z", "2011-12-31T22:00:00Z"},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			s := parse(t, test.expression, loadZone(t, test.zone))
			if got := runsBetween(t, s, test.from, test.to); !slices.Equal(got, test.want) {
				t.Errorf("runs = %v, want %v", got, test.want)
			}
		})
	}
}

type fieldSet map[int]bool

func expandField(t *testing.T, field string, lowest, highest int) fieldSet {
	t.Helper()
	set := fieldSet{}
	for part := range strings.SplitSeq(field, ",") {
		span, stepText, stepped := strings.Cut(part, "/")
		step := 1
		var err error
		if stepped {
			step, err = strconv.Atoi(stepText)
		}
		low, high := lowest, highest
		if span != "*" {
			lowText, highText, ranged := strings.Cut(span, "-")
			low, err = strconv.Atoi(lowText)
			high = low
			if ranged {
				high, err = strconv.Atoi(highText)
			}
		}
		if err != nil {
			t.Fatalf("expand %q: %v", field, err)
		}
		for value := low; value <= high; value += step {
			set[value] = true
		}
	}
	return set
}

func wallClockMatcher(t *testing.T, expression string, location *time.Location) func(time.Time) bool {
	t.Helper()
	fields := strings.Fields(expression)
	minutes := expandField(t, fields[0], 0, 59)
	hours := expandField(t, fields[1], 0, 23)
	days := expandField(t, fields[2], 1, 31)
	months := expandField(t, fields[3], 1, 12)
	weekdays := expandField(t, fields[4], 0, 6)
	return func(at time.Time) bool {
		local := at.In(location)
		day := days[local.Day()]
		weekday := weekdays[int(local.Weekday())]
		dayMatches := day && weekday
		if fields[2] != "*" && fields[4] != "*" {
			dayMatches = day || weekday
		}
		return minutes[local.Minute()] && hours[local.Hour()] && months[int(local.Month())] && dayMatches
	}
}

func offsetTransitions(location *time.Location, from, to time.Time) []time.Time {
	transitions := []time.Time{}
	for day := from; day.Before(to); day = day.Add(24 * time.Hour) {
		_, before := day.In(location).Zone()
		_, after := day.Add(24 * time.Hour).In(location).Zone()
		if before != after {
			transitions = append(transitions, day)
		}
	}
	return transitions
}

func TestMatchesWallClockAroundOffsetChanges(t *testing.T) {
	zones := []string{
		"America/New_York", "Australia/Lord_Howe", "America/Sao_Paulo", "America/Havana",
		"America/Santiago", "Asia/Gaza", "America/Asuncion", "Pacific/Apia",
	}
	expressions := []string{
		"*/15 * * * *", "0 */6 * * *", "30 1 * * *", "30 2 * * *", "0 0 * * *",
		"30 0 * * *", "0 23 * * *", "0 0 * * 0", "0 12 1,15 * 1", "*/20 1,2 * * *",
	}
	for _, zone := range zones {
		t.Run(zone, func(t *testing.T) {
			t.Parallel()
			location := loadZone(t, zone)
			transitions := offsetTransitions(location, instant(t, "2011-01-01T00:00:00Z"), instant(t, "2012-01-15T00:00:00Z"))
			if len(transitions) == 0 {
				t.Fatal("no transitions found")
			}
			for _, expression := range expressions {
				s := parse(t, expression, location)
				matches := wallClockMatcher(t, expression, location)
				for _, transition := range transitions {
					from := transition.Add(-72 * time.Hour)
					to := transition.Add(96 * time.Hour)
					previous := time.Time{}
					for minute := from; minute.Before(to); minute = minute.Add(time.Minute) {
						if !matches(minute) {
							continue
						}
						if !previous.IsZero() {
							next, ok := s.Next(previous)
							if !ok || !next.Equal(minute) {
								t.Fatalf("%q: Next(%s) = %s, want %s", expression, previous.In(location), next.In(location), minute.In(location))
							}
							if got := s.RoundUp(previous.Add(time.Nanosecond)); !got.Equal(minute) {
								t.Fatalf("%q: RoundUp after %s = %s, want %s", expression, previous.In(location), got, minute.In(location))
							}
							last, ok := s.LastAtOrBefore(minute.Add(-time.Nanosecond))
							if !ok || !last.Equal(previous) {
								t.Fatalf("%q: LastAtOrBefore(before %s) = %s, want %s", expression, minute.In(location), last.In(location), previous.In(location))
							}
						}
						if got := s.RoundUp(minute); !got.Equal(minute) {
							t.Fatalf("%q: RoundUp(%s) = %s, not idempotent", expression, minute.In(location), got.In(location))
						}
						previous = minute
					}
				}
			}
		})
	}
}

func TestAgreesWithRobfigWithoutOffsetChanges(t *testing.T) {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	expressions := []string{
		"* * * * *", "*/7 3-5 * * *", "0 0 * * 0", "0 0 1 * *", "0 12 1,15 * 1",
		"0 12 */2 * 1", "0 12 13 * */3", "15 2 * 3,10,11 *", "0 0 31 * *", "5 4 ? jan-mar mon-fri", "0 0 29 2 *",
	}
	random := rand.New(rand.NewPCG(7, 11))
	for _, expression := range expressions {
		reference, err := parser.Parse(expression)
		if err != nil {
			t.Fatalf("robfig %q: %v", expression, err)
		}
		s := parse(t, expression, time.UTC)
		for range 300 {
			at := instant(t, "2026-01-01T00:00:00Z").Add(time.Duration(random.Int64N(int64(3 * 365 * 24 * time.Hour))))
			want := reference.Next(at.UTC())
			if got, ok := s.Next(at); !ok || !got.Equal(want) {
				t.Fatalf("%q: Next(%s) = %s, want %s", expression, at, got, want)
			}
		}
	}
}
