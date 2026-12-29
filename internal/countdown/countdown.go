package countdown

import (
	"slices"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
)

type Terms struct {
	Action       config.Action
	StaleAfter   config.Duration
	Notices      config.Notices
	LastActivity time.Time
}

type Entry struct {
	Before config.Duration
	Final  bool
}

type Delivery struct {
	Entry Entry
	At    time.Time
}

type State struct {
	Terms           Terms
	Due             time.Time
	ExpectedRun     time.Time
	Deliveries      []Delivery
	QueuedAnnounced bool
}

type StepKind int

const (
	StepNothing StepKind = iota
	StepNotice
	StepQueued
	StepAct
)

type Step struct {
	Kind     StepKind
	Entry    Entry
	Due      time.Time
	Exact    bool
	NextRun  bool
	Requoted bool
	Expired  bool
}

func Plan(c State, current Terms, now time.Time, s *schedule.Schedule) (State, Step) {
	if current.restarts(c.Terms) {
		c = State{Terms: current.recorded()}
	}
	switch c.Terms.Action {
	case config.ActionDelete, config.ActionArchive:
	case config.ActionNotify:
		if len(c.Deliveries) > 0 {
			return c, Step{}
		}
		return c, Step{Kind: StepNotice}
	default:
		return c, Step{}
	}
	if c.Terms.Notices.Empty() {
		return c, Step{Kind: StepAct}
	}
	if len(c.Terms.Notices.Durations) == 0 {
		return c, Step{}
	}
	return c, c.nextStep(now, s)
}

func Delivered(c State, step Step, now time.Time) State {
	switch step.Kind {
	case StepNotice:
	case StepQueued:
		c.QueuedAnnounced = true
		return c
	case StepNothing, StepAct:
		return c
	}
	floor := c.Terms.Notices.Floor()
	kept := slices.DeleteFunc(slices.Clone(c.Deliveries), func(delivery Delivery) bool {
		return delivery.Entry == step.Entry || step.Expired && delivery.Entry.isFloorNotice(floor)
	})
	c.Deliveries = append(kept, Delivery{Entry: step.Entry, At: now})
	if !step.Due.IsZero() && (c.Due.IsZero() || step.Requoted) {
		c.Due = step.Due
		c.ExpectedRun = time.Time{}
		if step.Exact {
			c.ExpectedRun = step.Due
		}
		c.QueuedAnnounced = false
	}
	return c
}

func Held(c State, now time.Time, s *schedule.Schedule) (State, Step) {
	if _, step := Plan(c, c.Terms, now, s); step.Kind != StepAct {
		return c, Step{}
	}
	expected := now
	if next, scheduled := s.Next(now); scheduled {
		expected = next
	}
	if !c.ExpectedRun.IsZero() && expected.After(c.ExpectedRun) {
		c.ExpectedRun = expected
	}
	if c.QueuedAnnounced {
		return c, Step{}
	}
	return c, Step{Kind: StepQueued, Due: c.Due, Exact: s != nil && !c.Due.IsZero()}
}

func (current Terms) restarts(recorded Terms) bool {
	return current.Action != recorded.Action ||
		current.StaleAfter != recorded.StaleAfter ||
		current.Notices.Final != recorded.Notices.Final ||
		!slices.Equal(slices.Sorted(slices.Values(current.Notices.Durations)), slices.Sorted(slices.Values(recorded.Notices.Durations))) ||
		current.recorded().LastActivity.After(recorded.LastActivity)
}

func (current Terms) recorded() Terms {
	current.Notices.Durations = slices.Clone(current.Notices.Durations)
	current.LastActivity = current.LastActivity.Truncate(time.Second)
	return current
}

func (c State) nextStep(now time.Time, s *schedule.Schedule) Step {
	period := c.Terms.Notices.Period()
	floor := c.Terms.Notices.Floor()
	first := c.Due.IsZero()
	expired := !first && !c.ExpectedRun.IsZero() && now.Sub(c.ExpectedRun) > time.Duration(floor)

	due := c.Due
	switch {
	case first:
		due = s.RoundUp(now.Add(time.Duration(period)))
	case s != nil:
		due = s.RoundUp(c.Due)
	}
	floorNoticeLate := !first && now.After(due.Add(-time.Duration(floor))) && !c.floorNoticeDeliveredInTime(due)
	owesFloorNotice := expired || floorNoticeLate
	if owesFloorNotice {
		due = s.RoundUp(now.Add(time.Duration(floor)))
	}
	requoted := !first && (!due.Equal(c.Due) || s != nil && c.ExpectedRun.IsZero())

	entry, isDue := mostUrgentDueEntry(c.Terms.Notices, due, now, s)
	switch {
	case owesFloorNotice:
		if !isDue || !entry.Final {
			entry = Entry{Before: floor}
		}
	case isDue && entry.moreUrgentThanAll(c.Deliveries):
	case first:
		entry = Entry{Before: period}
	case requoted:
		entry = mostUrgentDelivered(c.Deliveries)
	case !now.Before(due) && c.lastEntryDeliveredBefore(now):
		return Step{Kind: StepAct, Due: due}
	default:
		return Step{}
	}

	if !now.Before(due) {
		if next, scheduled := s.Next(now); scheduled {
			due = next
			requoted = !first
		}
	}
	return Step{
		Kind:     StepNotice,
		Entry:    entry,
		Due:      due,
		Exact:    s != nil,
		NextRun:  s == nil && !now.Before(due),
		Requoted: requoted,
		Expired:  expired,
	}
}

func mostUrgentDueEntry(notices config.Notices, due, now time.Time, s *schedule.Schedule) (Entry, bool) {
	finalDue := !now.Before(due)
	durationDue := func(before config.Duration) bool { return !now.Before(due.Add(-time.Duration(before))) }
	if next, scheduled := s.Next(now); scheduled {
		finalDue = !next.Before(due)
		durationDue = func(before config.Duration) bool { return next.After(due.Add(-time.Duration(before))) }
	}
	if notices.Final && finalDue {
		return Entry{Final: true}, true
	}
	for _, before := range slices.Sorted(slices.Values(notices.Durations)) {
		if durationDue(before) {
			return Entry{Before: before}, true
		}
	}
	return Entry{}, false
}

func (c State) floorNoticeDeliveredInTime(due time.Time) bool {
	floor := c.Terms.Notices.Floor()
	latest := due.Add(-time.Duration(floor))
	return slices.ContainsFunc(c.Deliveries, func(delivery Delivery) bool {
		return delivery.Entry.isFloorNotice(floor) && !delivery.At.After(latest)
	})
}

func (c State) lastEntryDeliveredBefore(now time.Time) bool {
	last := Entry{Final: true}
	if !c.Terms.Notices.Final {
		last = Entry{Before: c.Terms.Notices.Floor()}
	}
	return slices.ContainsFunc(c.Deliveries, func(delivery Delivery) bool {
		return delivery.Entry == last && delivery.At.Before(now)
	})
}

func (e Entry) moreUrgentThan(other Entry) bool {
	if e.Final || other.Final {
		return e.Final && !other.Final
	}
	return e.Before < other.Before
}

func (e Entry) moreUrgentThanAll(deliveries []Delivery) bool {
	return !slices.ContainsFunc(deliveries, func(delivery Delivery) bool { return !e.moreUrgentThan(delivery.Entry) })
}

func (e Entry) isFloorNotice(floor config.Duration) bool {
	return e.Final || e.Before == floor
}

func mostUrgentDelivered(deliveries []Delivery) Entry {
	urgent := Entry{}
	for index, delivery := range deliveries {
		if index == 0 || delivery.Entry.moreUrgentThan(urgent) {
			urgent = delivery.Entry
		}
	}
	return urgent
}
