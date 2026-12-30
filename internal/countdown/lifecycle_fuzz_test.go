package countdown_test

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/countdown"
	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
)

var fuzzExpressions = []string{
	"", sixHourly, hourly, daily, weekly, "0 0 1 * *", "0 0,1,10 * * *", "30 2 * * *", "30 1 * * *",
	"*/30 1-3 * * *", "0 9 * * 1-5", "0 0 1,2,20 * *",
}

var fuzzZones = []string{"UTC", "America/New_York", "Australia/Lord_Howe", "Asia/Gaza", "America/Havana"}

var fuzzDurations = []config.Duration{hour, 6 * hour, day, 2 * day, 7 * day, 30 * day}

type warning struct {
	at     time.Time
	quoted time.Time
}

type oracle struct {
	delivered   map[countdown.Entry]time.Time
	warning     warning
	firstNotice time.Time
	quoted      time.Time
	exact       bool
	expected    time.Time
}

type lifecycle struct {
	t         *testing.T
	random    *rand.Rand
	schedules []*schedule.Schedule
	schedule  *schedule.Schedule
	terms     countdown.Terms
	state     countdown.State
	oracle    oracle
	now       time.Time
	history   []string
}

func (l *lifecycle) fatalf(format string, args ...string) {
	l.t.Helper()
	for _, line := range l.history[max(0, len(l.history)-60):] {
		l.t.Log(line)
	}
	message := format
	for _, arg := range args {
		message += " " + arg
	}
	l.t.Fatalf("%s: %s (notices %v)", offset(l.now), message, l.terms.Notices)
}

func (l *lifecycle) randomTerms() countdown.Terms {
	terms := deleteTerms(config.Notices{})
	terms.LastActivity = l.now
	if l.random.IntN(20) == 0 {
		return terms
	}
	for _, duration := range fuzzDurations {
		if l.random.IntN(3) == 0 {
			terms.Notices.Durations = append(terms.Notices.Durations, duration)
		}
	}
	if len(terms.Notices.Durations) == 0 {
		terms.Notices.Durations = []config.Duration{fuzzDurations[l.random.IntN(len(fuzzDurations))]}
	}
	l.random.Shuffle(len(terms.Notices.Durations), func(i, j int) {
		terms.Notices.Durations[i], terms.Notices.Durations[j] = terms.Notices.Durations[j], terms.Notices.Durations[i]
	})
	terms.Notices.Final = l.random.IntN(2) == 0
	return terms
}

func (l *lifecycle) isLastEntry(entry countdown.Entry) bool {
	if l.terms.Notices.Final {
		return entry.Final
	}
	return entry.Before == l.terms.Notices.Floor()
}

func (l *lifecycle) checkAction() {
	l.t.Helper()
	if l.terms.Notices.Empty() {
		return
	}
	floor := time.Duration(l.terms.Notices.Floor())
	period := time.Duration(l.terms.Notices.Period())
	last := time.Time{}
	for entry, deliveredAt := range l.oracle.delivered {
		if l.isLastEntry(entry) {
			last = deliveredAt
		}
	}
	switch {
	case l.oracle.warning.at.IsZero():
		l.fatalf("acted without a floor notice that quoted a full floor")
	case l.now.Sub(l.oracle.warning.at) < floor || l.now.Before(l.oracle.warning.quoted):
		l.fatalf("acted less than the floor after the floor notice", offset(l.oracle.warning.at))
	case last.IsZero() || !last.Before(l.now):
		l.fatalf("acted without the last entry delivered in an earlier run")
	case l.oracle.firstNotice.IsZero() || l.now.Sub(l.oracle.firstNotice) < floor:
		l.fatalf("acted with less than the floor since the first notice")
	case l.now.Sub(l.oracle.firstNotice) < period:
		l.fatalf("acted before the notice period had passed since the first notice")
	case l.now.Before(l.oracle.quoted):
		l.fatalf("acted before the quoted time", offset(l.oracle.quoted))
	case !l.oracle.expected.IsZero() && l.now.Sub(l.oracle.expected) > floor:
		l.fatalf("acted on an expired quote", offset(l.oracle.expected))
	case l.schedule != nil && (!l.oracle.exact || !l.schedule.RoundUp(l.oracle.quoted).Equal(l.oracle.quoted)):
		l.fatalf("acted without quoting a scheduled run", offset(l.oracle.quoted))
	}
}

func (l *lifecycle) recordDelivery(step countdown.Step) {
	l.t.Helper()
	floor := l.terms.Notices.Floor()
	if step.Expired {
		if l.oracle.expected.IsZero() || l.now.Sub(l.oracle.expected) <= time.Duration(floor) {
			l.fatalf("expired a quote that had not expired")
		}
		for entry := range l.oracle.delivered {
			if entry.Final || entry.Before == floor {
				delete(l.oracle.delivered, entry)
			}
		}
		l.oracle.warning = warning{}
		if step.Due.Sub(l.now) < time.Duration(floor) {
			l.fatalf("new due time after expiry is closer than the floor", offset(step.Due))
		}
	}
	if !step.Expired && !step.Requoted {
		for entry := range l.oracle.delivered {
			if !moreUrgent(step.Entry, entry) {
				l.fatalf("sent an entry twice or a less urgent one", entryName(step.Entry), entryName(entry))
			}
		}
	}
	if step.NextRun && l.now.Before(step.Due) {
		l.fatalf("announced the next run before the due time", offset(step.Due))
	}
	if step.Due.Before(l.oracle.quoted) {
		l.fatalf("quoted time moved earlier", offset(step.Due), offset(l.oracle.quoted))
	}
	if !l.oracle.quoted.IsZero() && !step.Due.Equal(l.oracle.quoted) && !step.Requoted {
		l.fatalf("quoted time moved without saying so", offset(step.Due), offset(l.oracle.quoted))
	}
	if l.oracle.warning.at.IsZero() && (step.Entry.Final || step.Entry.Before == floor) {
		if step.Due.Sub(l.now) < time.Duration(floor) {
			l.fatalf("sent the only floor notice with less than the floor left", offset(step.Due))
		}
		l.oracle.warning = warning{at: l.now, quoted: step.Due}
	}
	l.oracle.delivered[step.Entry] = l.now
	if l.oracle.firstNotice.IsZero() {
		l.oracle.firstNotice = l.now
		l.oracle.expected = time.Time{}
		if step.Exact {
			l.oracle.expected = step.Due
		}
	}
	if step.Requoted {
		l.oracle.expected = time.Time{}
		if step.Exact {
			l.oracle.expected = step.Due
		}
	}
	l.oracle.quoted = step.Due
	l.oracle.exact = step.Exact
}

func moreUrgent(entry, than countdown.Entry) bool {
	if entry.Final || than.Final {
		return entry.Final && !than.Final
	}
	return entry.Before < than.Before
}

func storedTime(value time.Time) time.Time {
	if value.IsZero() {
		return time.Time{}
	}
	return time.Unix(value.Unix(), 0).UTC()
}

func stored(state countdown.State) countdown.State {
	state.Terms.LastActivity = storedTime(state.Terms.LastActivity)
	state.Due = storedTime(state.Due)
	state.ExpectedRun = storedTime(state.ExpectedRun)
	state.Terms.Notices.Durations = slices.Clone(state.Terms.Notices.Durations)
	state.Deliveries = slices.Clone(state.Deliveries)
	for index := range state.Deliveries {
		state.Deliveries[index].At = storedTime(state.Deliveries[index].At)
	}
	return state
}

type runConditions struct {
	deliveryFails int
	held          int
	actionFails   int
}

func (l *lifecycle) execute(conditions runConditions) (countdown.Step, bool) {
	l.t.Helper()
	l.state = stored(l.state)
	input := l.state
	planned, step := countdown.Plan(l.state, l.terms, l.now, l.schedule)
	l.history = append(l.history, offset(l.now)+" "+l.describeSchedule()+" kind="+string(rune('0'+int(step.Kind)))+" "+describe(step))
	if !reflect.DeepEqual(planned, input) {
		if len(planned.Deliveries) != 0 || !planned.Due.IsZero() {
			l.fatalf("Plan changed a countdown it did not restart")
		}
		l.oracle = oracle{delivered: map[countdown.Entry]time.Time{}}
		l.history = append(l.history, "restarted")
	}
	l.state = planned
	switch step.Kind {
	case countdown.StepNothing:
	case countdown.StepNotice:
		if l.random.IntN(100) < conditions.deliveryFails {
			l.history = append(l.history, "delivery failed")
		} else {
			l.recordDelivery(step)
			l.state = countdown.Delivered(l.state, step, l.now)
		}
	case countdown.StepAct:
		l.checkAction()
		if l.random.IntN(100) < conditions.held {
			held, queued := countdown.Held(l.state, l.now, l.schedule)
			l.history = append(l.history, "held")
			l.state = held
			expected := l.now
			if next, ok := l.schedule.Next(l.now); ok {
				expected = next
			}
			if !l.oracle.expected.IsZero() && expected.After(l.oracle.expected) {
				l.oracle.expected = expected
			}
			if queued.Kind == countdown.StepQueued && l.random.IntN(100) >= conditions.deliveryFails {
				l.state = countdown.Delivered(l.state, queued, l.now)
			}
			return step, false
		}
		if l.random.IntN(100) < conditions.actionFails {
			l.history = append(l.history, "action failed")
			return step, false
		}
		return step, true
	case countdown.StepQueued:
		l.fatalf("Plan returned a queued step")
	}
	return step, false
}

func (l *lifecycle) describeSchedule() string {
	for index, candidate := range l.schedules {
		if candidate == l.schedule {
			return "[" + fuzzExpressions[index%len(fuzzExpressions)] + "]"
		}
	}
	return "[?]"
}

func (l *lifecycle) randomSpan(limit time.Duration) time.Duration {
	return time.Duration(l.random.Int64N(int64(limit))).Truncate(time.Second) + time.Minute
}

func (l *lifecycle) advanceUnreliably() {
	if l.schedule == nil {
		limit := 12 * time.Hour
		if l.random.IntN(10) == 0 {
			limit = 45 * 24 * time.Hour
		}
		l.now = l.now.Add(l.randomSpan(limit))
		return
	}
	start := l.now
	switch l.random.IntN(20) {
	case 0:
		start = start.Add(l.randomSpan(45 * 24 * time.Hour))
	case 1, 2:
		start = start.Add(l.randomSpan(3 * 24 * time.Hour))
	}
	if l.random.IntN(8) == 0 {
		l.now = l.schedule.RunTime(start.Add(l.randomSpan(5 * time.Hour)))
		return
	}
	next, _ := l.schedule.Next(start)
	if l.random.IntN(8) == 0 {
		next = next.Add(l.randomSpan(30 * time.Minute))
	}
	l.now = l.schedule.RunTime(next)
}

func (l *lifecycle) advanceAsDeclared(interval time.Duration) {
	next, ok := l.schedule.Next(l.now)
	if !ok {
		l.now = l.now.Add(interval)
		return
	}
	switch l.random.IntN(4) {
	case 0:
		next = next.Add(l.randomSpan(schedule.StartTolerance - time.Minute))
	case 1:
		next = next.Add(-time.Duration(l.random.Int64N(int64(schedule.EarlyStartTolerance) + 1)))
	}
	l.now = l.schedule.RunTime(next)
}

func runLifecycle(t *testing.T, seed uint64) {
	t.Helper()
	random := rand.New(rand.NewPCG(seed, 0x626f6f6b))
	l := &lifecycle{
		t:      t,
		random: random,
		now:    epoch.Add(time.Duration(random.IntN(365*24)) * time.Hour),
		oracle: oracle{delivered: map[countdown.Entry]time.Time{}},
	}
	for range 2 {
		location, err := time.LoadLocation(fuzzZones[random.IntN(len(fuzzZones))])
		if err != nil {
			t.Fatal(err)
		}
		for _, expression := range fuzzExpressions {
			l.schedules = append(l.schedules, cronSchedule(t, expression, location))
		}
	}
	l.schedule = l.schedules[random.IntN(len(l.schedules))]
	l.terms = l.randomTerms()

	conditions := runConditions{deliveryFails: random.IntN(70), held: random.IntN(60), actionFails: random.IntN(40)}
	scheduleChanges := random.IntN(2) == 0
	for range 20 + random.IntN(300) {
		if _, acted := l.execute(conditions); acted {
			return
		}
		if scheduleChanges && random.IntN(25) == 0 {
			l.schedule = l.schedules[random.IntN(len(l.schedules))]
		}
		if random.IntN(400) == 0 {
			l.terms = l.randomTerms()
		}
		if random.IntN(12) == 0 {
			continue
		}
		l.advanceUnreliably()
	}

	floor := time.Duration(l.terms.Notices.Floor())
	interval := []time.Duration{time.Hour, 7 * time.Hour, 26 * time.Hour}[random.IntN(3)]
	limit := time.Time{}
	runsPastLimit := 0
	expiries := 0
	moves := 0
	l.history = append(l.history, "runs as declared from here")
	for range 20000 {
		l.advanceAsDeclared(interval)
		due := l.state.Due
		step, acted := l.execute(runConditions{})
		if acted {
			return
		}
		if !due.IsZero() && !l.state.Due.Equal(due) {
			moves++
			limit = time.Time{}
		}
		if moves > 1 {
			l.fatalf("due time moved twice although every run happened")
		}
		if step.Expired {
			expiries++
		}
		if expiries > 1 {
			l.fatalf("expired twice although every run happened")
		}
		if limit.IsZero() || step.Expired {
			runsPastLimit = 0
			limit = l.now.Add(floor)
			if l.state.Due.After(limit) {
				limit = l.state.Due
			}
		}
		if !l.now.Before(limit) {
			runsPastLimit++
		}
		if runsPastLimit > 3 {
			l.fatalf("countdown did not finish")
		}
	}
	l.fatalf("countdown ran for too long")
}

func FuzzLifecycle(f *testing.F) {
	for seed := range uint64(3000) {
		f.Add(seed)
	}
	f.Fuzz(runLifecycle)
}

func TestFuzzExpressionsAreDistinct(t *testing.T) {
	sorted := slices.Clone(fuzzExpressions)
	slices.Sort(sorted)
	if len(slices.Compact(sorted)) != len(fuzzExpressions) {
		t.Error("duplicate fuzz expression")
	}
}
