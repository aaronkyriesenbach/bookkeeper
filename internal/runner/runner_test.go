package runner_test

import (
	"slices"
	"testing"
	"time"
)

func TestAWeeklyScheduleWhoseRunsStartASecondEarlyStillActs(t *testing.T) {
	h := newHarness(t, "0 0 * * 0")
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	firstSunday := at(3)
	if firstSunday.Weekday() != time.Sunday {
		t.Fatal("the test day is not a Sunday")
	}

	for week := range 20 {
		h.run(firstSunday.Add(time.Duration(week)*7*day - time.Second))
	}

	if got := deleted(alice.Mutations()); !slices.Equal(got, []string{"feature"}) {
		t.Errorf("deleted %v", got)
	}
}
