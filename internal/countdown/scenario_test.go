package countdown_test

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/countdown"
	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
)

const (
	hour = config.Duration(time.Hour)
	day  = 24 * hour

	sixHours = 6 * time.Hour
	week     = 7 * 24 * time.Hour

	sixHourly = "0 */6 * * *"
	hourly    = "0 * * * *"
	daily     = "0 0 * * *"
	weekly    = "0 0 * * 0"
)

var epoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func at(days, hours int) time.Time {
	return epoch.Add(time.Duration(days)*24*time.Hour + time.Duration(hours)*time.Hour)
}

func offset(t time.Time) string {
	since := t.Sub(epoch)
	text := fmt.Sprintf("%dd", since/(24*time.Hour))
	if hours := since % (24 * time.Hour) / time.Hour; hours != 0 {
		text += fmt.Sprintf("%dh", hours)
	}
	if minutes := since % time.Hour / time.Minute; minutes != 0 {
		text += fmt.Sprintf("%dm", minutes)
	}
	return text
}

func entryName(entry countdown.Entry) string {
	if entry.Final {
		return "final"
	}
	return offset(epoch.Add(time.Duration(entry.Before)))
}

func describe(step countdown.Step) string {
	words := []string{entryName(step.Entry)}
	if !step.Due.IsZero() {
		words = append(words, "due", offset(step.Due))
	}
	if !step.Exact && !step.Due.IsZero() {
		words = append(words, "on-or-after")
	}
	if step.NextRun {
		words = append(words, "next-run")
	}
	if step.Requoted {
		words = append(words, "requoted")
	}
	if step.Expired {
		words = append(words, "expired")
	}
	return strings.Join(words, " ")
}

func notices(final bool, durations ...config.Duration) config.Notices {
	return config.Notices{Durations: durations, Final: final}
}

func defaultNotices() config.Notices {
	return notices(true, 30*day, 7*day, day)
}

func deleteTerms(entries config.Notices) countdown.Terms {
	return countdown.Terms{
		Action:       config.ActionDelete,
		StaleAfter:   90 * day,
		Notices:      entries,
		LastActivity: epoch,
	}
}

func cronSchedule(t testing.TB, expression string, location *time.Location) *schedule.Schedule {
	t.Helper()
	if expression == "" {
		return nil
	}
	parsed, err := schedule.Parse(expression, location)
	if err != nil {
		t.Fatalf("parse %q: %v", expression, err)
	}
	return parsed
}

type simulation struct {
	t        *testing.T
	schedule *schedule.Schedule
	terms    countdown.Terms
	state    countdown.State
	fails    func(now time.Time) bool
	log      []string
	acted    bool
}

func simulate(t *testing.T, expression string, entries config.Notices) *simulation {
	t.Helper()
	return &simulation{
		t:        t,
		schedule: cronSchedule(t, expression, time.UTC),
		terms:    deleteTerms(entries),
		fails:    func(time.Time) bool { return false },
	}
}

func (m *simulation) use(expression string) {
	m.t.Helper()
	m.schedule = cronSchedule(m.t, expression, time.UTC)
}

func (m *simulation) run(now time.Time) {
	if m.acted {
		return
	}
	state, step := countdown.Plan(m.state, m.terms, now, m.schedule)
	m.state = state
	switch step.Kind {
	case countdown.StepNothing:
	case countdown.StepAct:
		m.acted = true
		m.log = append(m.log, offset(now)+" act")
	case countdown.StepNotice:
		line := offset(now) + " " + describe(step)
		if m.fails(now) {
			line += " FAILED"
		} else {
			m.state = countdown.Delivered(m.state, step, now)
		}
		m.log = append(m.log, line)
	case countdown.StepQueued:
		m.t.Fatalf("Plan returned a queued step at %s", offset(now))
	}
}

func (m *simulation) every(from, to time.Time, interval time.Duration, missed ...time.Time) {
	for now := from; !now.After(to); now = now.Add(interval) {
		if !slices.ContainsFunc(missed, now.Equal) {
			m.run(now)
		}
	}
}

func (m *simulation) expect(want ...string) {
	m.t.Helper()
	if !slices.Equal(m.log, want) {
		m.t.Errorf("log:\n  %s\nwant:\n  %s", strings.Join(m.log, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestS2SixHourlyDefaultNotices(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d",
		"119d18h final due 120d",
		"120d act",
	)
}

func TestS3FloorNoticeFailsOnce(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.fails = func(now time.Time) bool { return now.Equal(at(119, 0)) }
	m.every(at(90, 0), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d FAILED",
		"119d6h 1d due 120d6h requoted",
		"120d final due 120d6h",
		"120d6h act",
	)
}

func TestS3NoActionUntilFloorNoticeAfterExpiryIsDelivered(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	m.fails = func(now time.Time) bool { return now.Before(at(130, 18)) }
	m.every(at(130, 0), at(140, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d",
		"119d18h final due 120d",
		"130d 1d due 131d requoted expired FAILED",
		"130d6h 1d due 131d6h requoted expired FAILED",
		"130d12h 1d due 131d12h requoted expired FAILED",
		"130d18h 1d due 131d18h requoted expired",
		"131d12h final due 131d18h",
		"131d18h act",
	)
}

func TestS4TwoMonthsWithoutEvaluation(t *testing.T) {
	cases := []struct {
		name    string
		stopped time.Time
		before  []string
	}{
		{"before the floor notice", at(113, 0), []string{"90d 30d due 120d", "113d 7d due 120d"}},
		{"after the final notice", at(119, 18), []string{"90d 30d due 120d", "113d 7d due 120d", "119d 1d due 120d", "119d18h final due 120d"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			m := simulate(t, sixHourly, defaultNotices())
			m.every(at(90, 0), test.stopped, sixHours)
			m.every(at(175, 0), at(185, 0), sixHours)
			m.expect(append(test.before,
				"175d 1d due 176d requoted expired",
				"175d18h final due 176d",
				"176d act",
			)...)
		})
	}
}

func TestS5MissedRunThatDelaysNeitherTheFloorNoticeNorTheLastEntry(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(130, 0), sixHours, at(113, 0), at(120, 0))
	m.expect(
		"90d 30d due 120d",
		"113d6h 7d due 120d",
		"119d 1d due 120d",
		"119d18h final due 120d",
		"120d6h act",
	)
}

func TestS5MissedFloorNoticeRunMovesTheDueTime(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(130, 0), sixHours, at(119, 0))
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d6h 1d due 120d6h requoted",
		"120d final due 120d6h",
		"120d6h act",
	)
}

func TestS5MissedFinalRunMovesItOneRun(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(130, 0), sixHours, at(119, 18))
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d",
		"120d final due 120d6h requoted",
		"120d6h act",
	)
}

func TestS5MissedDueRunOnAWeeklyScheduleExpires(t *testing.T) {
	m := simulate(t, weekly, defaultNotices())
	m.every(at(3, 0), at(80, 0), week, at(38, 0))
	m.expect(
		"3d 30d due 38d",
		"31d final due 38d",
		"45d final due 52d requoted expired",
		"52d act",
	)
}

func TestExpiryStartsAfterTheFloor(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	onTime := *m
	onTime.log = slices.Clone(m.log)
	m.run(at(121, 6))
	onTime.run(at(121, 0))
	if !onTime.acted {
		t.Errorf("did not act within the floor after the due time: %v", onTime.log)
	}
	if m.acted || m.log[len(m.log)-1] != "121d6h 1d due 122d6h requoted expired" {
		t.Errorf("did not expire past the floor: %v", m.log)
	}
}

func TestUnevenScheduleSendsTheFloorNoticeAtExpiry(t *testing.T) {
	m := simulate(t, "0 0,1,10 * * *", notices(false, 30*day, 5*hour))
	runs := []time.Time{}
	for dayNumber := range 60 {
		runs = append(runs, at(dayNumber, 0), at(dayNumber, 1), at(dayNumber, 10))
	}
	for _, now := range runs {
		if now.Before(at(30, 0)) || now.Equal(at(40, 0)) {
			m.run(now)
		}
	}
	for _, now := range runs {
		if now.After(at(40, 0)) {
			m.run(now)
		}
	}
	m.expect(
		"0d 30d due 30d",
		"29d10h 0d5h due 30d",
		"40d 0d5h due 40d10h requoted expired",
		"40d10h act",
	)
}

func TestS7DeclaredRunsKeepTheFloorAndFinish(t *testing.T) {
	cases := []struct {
		name       string
		expression string
		zone       string
		interval   time.Duration
	}{
		{"six-hourly", sixHourly, "UTC", 0},
		{"daily", daily, "UTC", 0},
		{"weekly", weekly, "UTC", 0},
		{"monthly", "0 0 1 * *", "UTC", 0},
		{"uneven", "0 0,1,10 * * *", "UTC", 0},
		{"weekdays", "0 9 * * 1-5", "UTC", 0},
		{"daily over spring forward", "30 2 * * *", "America/New_York", 0},
		{"daily over fall back", "30 1 * * *", "America/New_York", 0},
		{"half hour daylight saving", "30 1 * * *", "Australia/Lord_Howe", 0},
		{"midnight daylight saving", "0 0 * * *", "America/Havana", 0},
		{"no schedule", "", "UTC", 5 * time.Hour},
		{"no schedule and rare runs", "", "UTC", 9 * 24 * time.Hour},
	}
	entryLists := []config.Notices{
		defaultNotices(),
		notices(false, 30*day),
		notices(true, day),
		notices(false, 30*day, hour),
		notices(true, 2*day, 14*day),
	}
	for _, test := range cases {
		location, err := time.LoadLocation(test.zone)
		if err != nil {
			t.Fatalf("load %s: %v", test.zone, err)
		}
		s := cronSchedule(t, test.expression, location)
		for _, entries := range entryLists {
			for startMonth := range 12 {
				start := epoch.AddDate(0, startMonth, 3)
				assertFinishesWithFloor(t, test.name, s, entries, start, test.interval)
			}
		}
	}
}

func assertFinishesWithFloor(t *testing.T, name string, s *schedule.Schedule, entries config.Notices, start time.Time, interval time.Duration) {
	t.Helper()
	now := start
	if next, ok := s.Next(start); ok {
		now = next
	}
	terms := deleteTerms(entries)
	state := countdown.State{}
	first := time.Time{}
	lastEntry := time.Time{}
	for range 2000 {
		planned, step := countdown.Plan(state, terms, now, s)
		state = planned
		if step.Expired {
			t.Errorf("%s %v from %s: expired although every run happened", name, entries, start)
			return
		}
		if step.Kind == countdown.StepAct {
			if now.Sub(first) < time.Duration(entries.Floor()) || lastEntry.IsZero() || !lastEntry.Before(now) {
				t.Errorf("%s %v: acted at %s, first notice %s, last entry %s", name, entries, now, first, lastEntry)
			}
			return
		}
		if step.Kind == countdown.StepNotice {
			state = countdown.Delivered(state, step, now)
			if first.IsZero() {
				first = now
			}
			if step.Entry.Final == entries.Final && (entries.Final || step.Entry.Before == entries.Floor()) {
				lastEntry = now
			}
		}
		if next, ok := s.Next(now); ok {
			now = next
		} else {
			now = now.Add(interval)
		}
	}
	t.Errorf("%s %v from %s: never finished", name, entries, start)
}

type queueItem struct {
	state  countdown.State
	due    time.Time
	queued int
	acted  time.Time
}

func TestS8CapAnnouncesQueuedOnceAndMovesNoDueTime(t *testing.T) {
	const itemCount, actionCap = 200, 20
	s := cronSchedule(t, sixHourly, time.UTC)
	terms := deleteTerms(defaultNotices())
	items := make([]queueItem, itemCount)
	for now := at(90, 0); !now.After(at(130, 0)); now = now.Add(sixHours) {
		ready := []int{}
		for index := range items {
			item := &items[index]
			if !item.acted.IsZero() || now.Before(at(90, 6*(index%4))) {
				continue
			}
			planned, step := countdown.Plan(item.state, terms, now, s)
			item.state = planned
			if step.Expired || step.Requoted {
				t.Fatalf("item %d: due time moved at %s: %s", index, offset(now), describe(step))
			}
			switch step.Kind {
			case countdown.StepNothing, countdown.StepQueued:
			case countdown.StepNotice:
				item.state = countdown.Delivered(item.state, step, now)
				if item.due.IsZero() {
					item.due = step.Due
				}
			case countdown.StepAct:
				ready = append(ready, index)
			}
		}
		slices.SortStableFunc(ready, func(a, b int) int {
			return cmp.Compare(items[a].state.Due.Unix(), items[b].state.Due.Unix())
		})
		for position, index := range ready {
			item := &items[index]
			if position < actionCap {
				item.acted = now
				continue
			}
			held, step := countdown.Held(item.state, now, s)
			item.state = held
			if step.Kind == countdown.StepQueued {
				if !step.Due.Equal(item.due) {
					t.Fatalf("item %d: queued notice quotes %s", index, offset(step.Due))
				}
				item.queued++
				item.state = countdown.Delivered(item.state, step, now)
			}
			if !item.state.Due.Equal(item.due) {
				t.Fatalf("item %d: held item moved its due time", index)
			}
		}
	}
	latest := time.Time{}
	for index, item := range items {
		if item.acted.IsZero() {
			t.Fatalf("item %d never acted", index)
		}
		if item.queued > 1 {
			t.Errorf("item %d announced queued %d times", index, item.queued)
		}
		if item.acted.After(latest) {
			latest = item.acted
		}
	}
	if !latest.Equal(at(122, 6)) {
		t.Errorf("last action at %s, want 122d6h", offset(latest))
	}
}

func TestHeldIgnoresCountdownsThatAreNotReady(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	for _, now := range []time.Time{at(119, 18), at(130, 0)} {
		held, step := countdown.Held(m.state, now, m.schedule)
		if step.Kind != countdown.StepNothing || !held.ExpectedRun.Equal(m.state.ExpectedRun) {
			t.Errorf("Held at %s changed a countdown that was not ready: %+v", offset(now), step)
		}
	}
}

func (m *simulation) hold(now time.Time, delivered bool) countdown.Step {
	m.t.Helper()
	held, step := countdown.Held(m.state, now, m.schedule)
	m.state = held
	if delivered {
		m.state = countdown.Delivered(held, step, now)
	}
	return step
}

func TestHeldItemIsExpectedOnTheNextRun(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	if step := m.hold(at(120, 0), false); step.Kind != countdown.StepQueued {
		t.Fatalf("first hold = %+v", step)
	}
	if step := m.hold(at(120, 6), true); step.Kind != countdown.StepQueued {
		t.Fatalf("undelivered queued notice was not repeated: %+v", step)
	}
	if step := m.hold(at(120, 12), true); step.Kind != countdown.StepNothing {
		t.Fatalf("queued announced twice: %+v", step)
	}
	late := *m
	late.log = slices.Clone(m.log)
	m.run(at(121, 18))
	if !m.acted {
		t.Errorf("did not act within the floor after the expected run: %v", m.log)
	}
	late.run(at(122, 0))
	if late.acted || late.log[len(late.log)-1] != "122d 1d due 123d requoted expired" {
		t.Errorf("did not expire past the floor after the expected run: %v", late.log)
	}
}

func TestHeldAfterScheduleRemovalKeepsTheExactQuoteExpiring(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	m.use("")
	step := m.hold(at(120, 0), true)
	if step.Kind != countdown.StepQueued || step.Exact {
		t.Fatalf("queued step = %+v", step)
	}
	m.run(at(150, 0))
	m.every(at(150, 6), at(152, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d",
		"119d18h final due 120d",
		"150d 1d due 151d on-or-after requoted expired",
		"151d final due 151d on-or-after next-run",
		"151d6h act",
	)
}

func TestHeldWithoutScheduleThenAddingOneRequotes(t *testing.T) {
	m := simulate(t, "", defaultNotices())
	m.every(at(90, 0), at(120, 0), sixHours)
	if step := m.hold(at(120, 6), true); step.Kind != countdown.StepQueued {
		t.Fatalf("queued step = %+v", step)
	}
	m.use(sixHourly)
	m.every(at(150, 0), at(151, 0), sixHours)
	m.expect(
		"90d 30d due 120d on-or-after",
		"113d 7d due 120d on-or-after",
		"119d 1d due 120d on-or-after",
		"120d final due 120d on-or-after next-run",
		"150d final due 150d6h requoted",
		"150d6h act",
	)
}

func TestS10ChangedTermsRestart(t *testing.T) {
	cases := []struct {
		name    string
		change  func(*countdown.Terms)
		restart bool
	}{
		{"newer activity", func(terms *countdown.Terms) { terms.LastActivity = at(100, 0) }, true},
		{"action", func(terms *countdown.Terms) { terms.Action = config.ActionArchive }, true},
		{"staleAfter", func(terms *countdown.Terms) { terms.StaleAfter = 91 * day }, true},
		{"notice duration", func(terms *countdown.Terms) { terms.Notices = notices(true, 30*day, 7*day, 2*day) }, true},
		{"notice added", func(terms *countdown.Terms) { terms.Notices = notices(true, 30*day, 14*day, 7*day, day) }, true},
		{"final removed", func(terms *countdown.Terms) { terms.Notices = notices(false, 30*day, 7*day, day) }, true},
		{"notice order", func(terms *countdown.Terms) { terms.Notices = notices(true, day, 30*day, 7*day) }, false},
		{"older activity", func(terms *countdown.Terms) { terms.LastActivity = epoch.Add(-time.Hour) }, false},
		{"sub-second activity", func(terms *countdown.Terms) { terms.LastActivity = epoch.Add(time.Millisecond) }, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			m := simulate(t, sixHourly, defaultNotices())
			m.every(at(90, 0), at(119, 18), sixHours)
			test.change(&m.terms)
			m.log = nil
			m.run(at(120, 0))
			if test.restart {
				m.expect("120d 30d due 150d")
				return
			}
			m.expect("120d act")
		})
	}
}

func TestS10DiscardedCountdownStartsAFullPeriod(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	m.state = countdown.State{}
	m.log = nil
	m.run(at(120, 0))
	m.expect("120d 30d due 150d")
}

func TestPlanRestartsEvenWhenTheNoticeFails(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	m.terms.LastActivity = at(119, 20)
	m.fails = func(time.Time) bool { return true }
	m.run(at(120, 0))
	if !m.state.Due.IsZero() || len(m.state.Deliveries) != 0 || !m.state.Terms.LastActivity.Equal(at(119, 20)) {
		t.Errorf("state was not restarted: %+v", m.state)
	}
}

func TestS11NoticeLists(t *testing.T) {
	cases := []struct {
		name    string
		entries config.Notices
		want    []string
	}{
		{"empty acts without notice", notices(false), []string{"90d act"}},
		{"single duration", notices(false, 30*day), []string{"90d 30d due 120d", "120d act"}},
		{"duration and final", notices(true, day), []string{"90d 1d due 91d", "90d18h final due 91d", "91d act"}},
		{"any order", notices(true, 30*day, day), []string{"90d 30d due 120d", "119d 1d due 120d", "119d18h final due 120d", "120d act"}},
		{"reversed order", notices(true, day, 30*day), []string{"90d 30d due 120d", "119d 1d due 120d", "119d18h final due 120d", "120d act"}},
		{"final alone never acts", notices(true), nil},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			m := simulate(t, sixHourly, test.entries)
			m.every(at(90, 0), at(130, 0), sixHours)
			m.expect(test.want...)
		})
	}
}

func TestOnlyDeleteAndArchiveAct(t *testing.T) {
	cases := []struct {
		action config.Action
		want   []string
	}{
		{config.ActionNotify, []string{"90d 0d"}},
		{config.Action(""), nil},
		{config.Action("purge"), nil},
		{config.ActionArchive, []string{"90d act"}},
	}
	for _, test := range cases {
		m := simulate(t, sixHourly, notices(false))
		m.terms.Action = test.action
		m.every(at(90, 0), at(400, 0), sixHours)
		m.expect(test.want...)
	}
}

func TestNotifySendsOneNoticeAndRetries(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.terms.Action = config.ActionNotify
	m.fails = func(now time.Time) bool { return now.Equal(at(90, 0)) }
	m.every(at(90, 0), at(400, 0), sixHours)
	m.expect("90d 0d FAILED", "90d6h 0d")
}

func TestOnlyTheMostUrgentEntryIsSent(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.run(at(90, 0))
	m.every(at(119, 0), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"119d 1d due 120d",
		"119d18h final due 120d",
		"120d act",
	)
}

func TestFloorNoticeFailingUntilTheDueTimeKeepsTheFullFloor(t *testing.T) {
	m := simulate(t, sixHourly, notices(false, 30*day, day))
	m.fails = func(now time.Time) bool { return !now.Before(at(119, 0)) && now.Before(at(120, 0)) }
	m.every(at(90, 0), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"119d 1d due 120d FAILED",
		"119d6h 1d due 120d6h requoted FAILED",
		"119d12h 1d due 120d12h requoted FAILED",
		"119d18h 1d due 120d18h requoted FAILED",
		"120d 1d due 121d requoted",
		"121d act",
	)
}

func TestFloorNoticeFailingAcrossTheDueTimeHoldsBackTheFinalNotice(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.fails = func(now time.Time) bool { return !now.Before(at(119, 0)) && !now.After(at(120, 0)) }
	m.every(at(90, 0), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d FAILED",
		"119d6h 1d due 120d6h requoted FAILED",
		"119d12h 1d due 120d12h requoted FAILED",
		"119d18h 1d due 120d18h requoted FAILED",
		"120d 1d due 121d requoted FAILED",
		"120d6h 1d due 121d6h requoted",
		"121d final due 121d6h",
		"121d6h act",
	)
}

func TestFloorNoticeFailingUntilTheFinalRun(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.fails = func(now time.Time) bool { return !now.Before(at(119, 0)) && now.Before(at(119, 18)) }
	m.every(at(90, 0), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d FAILED",
		"119d6h 1d due 120d6h requoted FAILED",
		"119d12h 1d due 120d12h requoted FAILED",
		"119d18h 1d due 120d18h requoted",
		"120d12h final due 120d18h",
		"120d18h act",
	)
}

func TestFailedFinalNoticeAfterAnOnTimeFloorNoticeMovesOneRun(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.fails = func(now time.Time) bool { return now.Equal(at(119, 18)) }
	m.every(at(90, 0), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d",
		"119d18h final due 120d FAILED",
		"120d final due 120d6h requoted",
		"120d6h act",
	)
}

func TestFinalNoticeInPlaceOfTheFloorNoticeInTimeIsNotPushed(t *testing.T) {
	weeklyRuns := simulate(t, weekly, defaultNotices())
	weeklyRuns.every(at(3, 0), at(80, 0), week)
	weeklyRuns.expect(
		"3d 30d due 38d",
		"31d final due 38d",
		"38d act",
	)

	uneven := simulate(t, "0 0,1,10 * * *", notices(true, 30*day, 5*hour))
	for dayNumber := range 60 {
		for _, hours := range []int{0, 1, 10} {
			uneven.run(at(dayNumber, hours))
		}
	}
	uneven.expect(
		"0d 30d due 30d",
		"29d10h final due 30d",
		"30d act",
	)
}

func TestUndeliveredFloorNoticeNeverMovesTheStoredDueTimeOrActs(t *testing.T) {
	for _, entries := range []config.Notices{notices(false, 30*day, day), defaultNotices()} {
		m := simulate(t, sixHourly, entries)
		m.fails = func(now time.Time) bool { return !now.Before(at(119, 0)) }
		m.every(at(90, 0), at(160, 0), sixHours)
		if m.acted || !m.state.Due.Equal(at(120, 0)) {
			t.Errorf("%v: acted %v, due %s", entries, m.acted, offset(m.state.Due))
		}
	}
}

func TestWithoutScheduleJitteredRunsKeepTheFloorAndFinish(t *testing.T) {
	cases := []struct {
		name     string
		interval time.Duration
		want     []string
	}{
		{"daily", 24*time.Hour + time.Minute, []string{
			"90d 30d due 120d on-or-after",
			"113d23m 7d due 120d on-or-after",
			"119d29m 1d due 120d29m on-or-after requoted",
			"120d30m final due 120d29m on-or-after next-run",
			"121d31m act",
		}},
		{"weekly", week + time.Minute, []string{
			"90d 30d due 120d on-or-after",
			"118d4m 7d due 120d on-or-after",
			"125d5m 1d due 126d5m on-or-after requoted",
			"132d6m final due 126d5m on-or-after next-run",
			"139d7m act",
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			m := simulate(t, "", defaultNotices())
			m.every(at(90, 0), at(200, 0), test.interval)
			m.expect(test.want...)
		})
	}
}

func TestMovedDueTimeExpiresFromTheNewTime(t *testing.T) {
	m := simulate(t, sixHourly, notices(false, 30*day, day))
	m.run(at(90, 0))
	m.run(at(119, 6))
	onTime := *m
	onTime.log = slices.Clone(m.log)
	onTime.run(at(121, 6))
	if !onTime.acted {
		t.Errorf("did not act within the floor after the moved due time: %v", onTime.log)
	}
	m.run(at(121, 12))
	m.expect(
		"90d 30d due 120d",
		"119d6h 1d due 120d6h requoted",
		"121d12h 1d due 122d12h requoted expired",
	)
}

func TestLateFloorNoticePastTheExpiryExpires(t *testing.T) {
	m := simulate(t, sixHourly, notices(false, 30*day, day))
	m.run(at(90, 0))
	m.run(at(121, 6))
	m.run(at(122, 6))
	m.expect(
		"90d 30d due 120d",
		"121d6h 1d due 122d6h requoted expired",
		"122d6h act",
	)
}

func TestHeldAfterAMovedDueTimeQuotesTheNewTime(t *testing.T) {
	m := simulate(t, sixHourly, notices(false, 30*day, day))
	m.run(at(90, 0))
	m.run(at(119, 6))
	if step := m.hold(at(120, 0), true); step.Kind != countdown.StepNothing {
		t.Fatalf("held before the moved due time: %+v", step)
	}
	if step := m.hold(at(120, 6), true); step.Kind != countdown.StepQueued || !step.Due.Equal(at(120, 6)) {
		t.Fatalf("queued step = %+v", step)
	}
	m.run(at(121, 12))
	m.expect(
		"90d 30d due 120d",
		"119d6h 1d due 120d6h requoted",
		"121d12h act",
	)
}

func TestScheduleChangeThatLeavesTheFullFloorIsNotPushedFurther(t *testing.T) {
	m := simulate(t, daily, defaultNotices())
	m.every(at(90, 0), at(118, 0), 24*time.Hour)
	m.use("0 12 * * *")
	m.every(at(119, 12), at(130, 12), 24*time.Hour)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d12h final due 120d12h requoted",
		"120d12h act",
	)
}

func TestScheduleChangeThatLeavesLessThanTheFloorMovesTheDueTime(t *testing.T) {
	m := simulate(t, sixHourly, notices(false, 30*day, day))
	m.fails = func(now time.Time) bool { return now.Equal(at(119, 0)) }
	m.every(at(90, 0), at(119, 0), sixHours)
	m.use(daily)
	m.every(at(120, 0), at(130, 0), 24*time.Hour)
	m.expect(
		"90d 30d due 120d",
		"119d 1d due 120d FAILED",
		"120d 1d due 121d requoted",
		"121d act",
	)
}

func TestSameRunNeverSendsAndActs(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	m.run(at(119, 18))
	if m.acted || len(m.log) != 4 {
		t.Errorf("second pass of one run did something: %v", m.log)
	}
}

func TestWithoutSchedule(t *testing.T) {
	m := simulate(t, "", defaultNotices())
	m.every(at(90, 0), at(120, 0), sixHours)
	m.run(at(120, 0))
	m.every(at(120, 6), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d on-or-after",
		"113d 7d due 120d on-or-after",
		"119d 1d due 120d on-or-after",
		"120d final due 120d on-or-after next-run",
		"120d6h act",
	)
}

func TestOldItemsGetTheFullNoticePeriod(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.terms.LastActivity = epoch.AddDate(-5, 0, 0)
	m.run(at(90, 0))
	m.expect("90d 30d due 120d")
}

func TestOffScheduleRunRoundsTheDueTimeUp(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.run(at(90, 3))
	m.expect("90d3h 30d due 120d6h")
}

func TestS12CoarserScheduleMovesLaterAndAnnounces(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(100, 0), sixHours)
	m.use(weekly)
	m.every(at(101, 0), at(140, 0), week)
	m.expect(
		"90d 30d due 120d",
		"101d 30d due 122d requoted",
		"115d final due 122d",
		"122d act",
	)
}

func TestS12FinerScheduleKeepsAScheduledDueTime(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(100, 0), sixHours)
	m.use(hourly)
	m.every(at(100, 1), at(130, 0), time.Hour)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d",
		"119d23h final due 120d",
		"120d act",
	)
}

func TestS12ShiftedScheduleMovesLater(t *testing.T) {
	m := simulate(t, daily, defaultNotices())
	m.every(at(90, 0), at(100, 0), 24*time.Hour)
	m.use("0 5 * * *")
	m.every(at(100, 5), at(130, 5), 24*time.Hour)
	m.expect(
		"90d 30d due 120d",
		"100d5h 30d due 120d5h requoted",
		"113d5h 7d due 120d5h",
		"119d5h final due 120d5h",
		"120d5h act",
	)
}

func TestS12UndeliveredMoveBlocksTheAction(t *testing.T) {
	m := simulate(t, daily, defaultNotices())
	m.every(at(90, 0), at(119, 0), 24*time.Hour)
	m.use("0 12 * * *")
	m.fails = func(now time.Time) bool { return now.Equal(at(119, 12)) }
	m.every(at(119, 12), at(130, 12), 24*time.Hour)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d final due 120d",
		"119d12h final due 120d12h requoted FAILED",
		"120d12h final due 121d12h requoted",
		"121d12h act",
	)
}

func TestS12RemovedScheduleStillExpiresAnExactQuote(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	m.use("")
	m.every(at(175, 0), at(185, 0), sixHours)
	m.expect(
		"90d 30d due 120d",
		"113d 7d due 120d",
		"119d 1d due 120d",
		"119d18h final due 120d",
		"175d 1d due 176d on-or-after requoted expired",
		"176d final due 176d on-or-after next-run",
		"176d6h act",
	)
}

func TestS12AddedScheduleQuotesTheExactTime(t *testing.T) {
	m := simulate(t, "", defaultNotices())
	m.every(at(90, 0), at(100, 0), sixHours)
	m.use(sixHourly)
	m.every(at(100, 6), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d on-or-after",
		"100d6h 30d due 120d requoted",
		"113d 7d due 120d",
		"119d 1d due 120d",
		"119d18h final due 120d",
		"120d act",
	)
}

func TestS12AddedScheduleAfterTheDueTime(t *testing.T) {
	m := simulate(t, "", defaultNotices())
	m.every(at(90, 0), at(120, 0), sixHours)
	m.use(sixHourly)
	m.every(at(120, 6), at(130, 0), sixHours)
	m.expect(
		"90d 30d due 120d on-or-after",
		"113d 7d due 120d on-or-after",
		"119d 1d due 120d on-or-after",
		"120d final due 120d on-or-after next-run",
		"120d6h final due 120d12h requoted",
		"120d12h act",
	)
}

func TestPlanAndDeliveredDoNotChangeTheirInput(t *testing.T) {
	m := simulate(t, sixHourly, defaultNotices())
	m.every(at(90, 0), at(119, 18), sixHours)
	before := fmt.Sprintf("%+v", m.state)
	planned, step := countdown.Plan(m.state, m.terms, at(130, 0), m.schedule)
	countdown.Delivered(planned, step, at(130, 0))
	if after := fmt.Sprintf("%+v", m.state); after != before {
		t.Errorf("input changed:\n%s\n%s", before, after)
	}
}
