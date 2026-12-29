package runner_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/fake"
)

func TestS1ClosedPullRequestStartsAFullNoticePeriod(t *testing.T) {
	h := newHarness(t, daily)
	feature := branch("feature", epoch)
	feature.OpenPullRequestHead = true
	alice := h.fake("alice", repository("1", "alice/one", feature))

	for number := 90; number < 455; number += 30 {
		expectLines(t, h.run(at(number)))
	}
	feature.OpenPullRequestHead = false
	alice.SetSnapshot(repository("1", "alice/one", feature))

	expectLines(t, h.run(at(455)), "branch feature will be deleted at "+date(485))
	h.runDays(456, 484)
	if got := alice.Mutations(); len(got) != 0 {
		t.Fatalf("acted before the full notice period: %v", got)
	}
	h.run(at(485))
	if got := deleted(alice.Mutations()); !slices.Equal(got, []string{"feature"}) {
		t.Errorf("deleted %v", got)
	}
}

func TestS2SixHourlyRunsDeleteOnDay120(t *testing.T) {
	h := newHarness(t, sixHourly)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	h.run(epoch)

	sent := []string{}
	for now := at(88); !now.After(at(123)); now = now.Add(6 * time.Hour) {
		for _, line := range h.run(now.Add(7 * time.Second)) {
			sent = append(sent, fmt.Sprintf("%dh %s", int(now.Sub(epoch).Hours()), line))
		}
		if mutated := len(alice.Mutations()) > 0; mutated != !now.Before(at(120)) {
			t.Fatalf("at %s: mutated %v", now, mutated)
		}
		if h.result.Failed {
			t.Fatalf("at %s: run reported a problem: %s", now, h.logs)
		}
	}
	notice := "branch feature will be deleted at " + date(120)
	expectLines(t, sent,
		"2160h "+notice,
		"2712h "+notice,
		"2856h "+notice,
		"2874h "+notice,
		"2880h deleted branch feature (was sha-feature)",
	)
	want := []fake.Call{{Method: fake.MethodDeleteBranch, Repository: "1", Branch: "feature", Tip: "sha-feature"}}
	if got := alice.Mutations(); !slices.Equal(got, want) {
		t.Errorf("mutations: %v", got)
	}
	if got := h.audit(); !slices.Equal(got, []audited{{branch: "feature", tip: "sha-feature", result: "done"}}) {
		t.Errorf("audit: %v", got)
	}
}

func TestS6FailedReadTakesNoActionAndKeepsTheCountdown(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	h.runDays(90, 119)
	before, _ := h.countdown("1", "feature")

	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodInspect {
			return errors.New("pull request lookup failed")
		}
		return nil
	}
	lines := h.run(at(120))
	if len(alice.Mutations()) != 0 {
		t.Fatal("acted after a failed read")
	}
	after, found := h.countdown("1", "feature")
	if !found || !reflect.DeepEqual(before, after) {
		t.Errorf("countdown changed: %v\n%+v\n%+v", found, before, after)
	}
	if !h.result.Failed || len(containing(lines, "pull request lookup failed")) != 1 {
		t.Errorf("failed %v, lines %v", h.result.Failed, lines)
	}

	alice.Intercept = nil
	h.run(at(121))
	if got := deleted(alice.Mutations()); !slices.Equal(got, []string{"feature"}) {
		t.Errorf("deleted %v", got)
	}
}

func TestInvalidRepositoryFileSkipsTheRepositoryAndKeepsState(t *testing.T) {
	h := newHarness(t, daily)
	snapshot := repository("1", "alice/one", branch("feature", epoch))
	alice := h.fake("alice", snapshot)
	h.runDays(90, 119)
	before, _ := h.countdown("1", "feature")

	broken := snapshot
	broken.Files = []forge.RepositoryFile{{Name: forge.RepositoryFileName, Content: []byte("surprise: true")}}
	alice.SetSnapshot(broken)
	lines := h.runDays(120, 130)

	if h.result.Failed {
		t.Error("an invalid repository file must not fail the run")
	}
	if got := containing(lines, "invalid repository file"); len(got) != 1 {
		t.Errorf("reported %d times: %v", len(got), lines)
	}
	after, found := h.countdown("1", "feature")
	if len(alice.Mutations()) != 0 || !found || !reflect.DeepEqual(before, after) {
		t.Fatalf("mutations %v, found %v, state %+v", alice.Mutations(), found, after)
	}

	alice.SetSnapshot(snapshot)
	expectLines(t, containing(h.run(at(131)), "will be deleted"), "branch feature will be deleted at "+date(132))
	if len(alice.Mutations()) != 0 {
		t.Fatal("acted on an expired quote")
	}
	h.run(at(132))
	if len(alice.Mutations()) != 1 {
		t.Errorf("mutations %v", alice.Mutations())
	}
}

func TestS9UpgradeFromNotifyStartsFresh(t *testing.T) {
	h := newHarness(t, daily)
	snapshot := repository("1", "alice/one", branch("feature", epoch))
	old := fake.New(forge.Capabilities{}, snapshot)
	h.forges["alice"] = old

	expectLines(t, h.runDays(90, 200), "branch feature is stale; no action will be taken")

	upgraded := h.fake("alice", snapshot)
	expectLines(t, h.run(at(201)), "branch feature will be deleted at "+date(231))
	h.runDays(202, 230)
	if len(upgraded.Mutations()) != 0 {
		t.Fatal("acted before a full notice period")
	}
	h.run(at(231))
	if len(upgraded.Mutations()) != 1 || len(old.Mutations()) != 0 {
		t.Errorf("mutations %v %v", upgraded.Mutations(), old.Mutations())
	}
}

func TestS10CountdownIsDiscarded(t *testing.T) {
	const days = config.Duration(day)
	changes := map[string]struct {
		change  func(h *harness, feature *forge.Branch)
		restart bool
	}{
		"activity": {change: func(_ *harness, feature *forge.Branch) {
			feature.Pushes = []forge.Event{{Actor: forge.Actor{Login: "alice"}, At: at(100)}}
		}},
		"ignoring":               {change: func(h *harness, _ *forge.Branch) { h.config.Branches.Ignore = []string{"feat*"} }},
		"protecting":             {change: func(_ *harness, feature *forge.Branch) { feature.Protected = true }},
		"opening a pull request": {change: func(_ *harness, feature *forge.Branch) { feature.OpenPullRequestBase = true }},
		"new unmerged commits":   {change: func(_ *harness, feature *forge.Branch) { feature.Merged = forge.MergeStatus{} }},
		"changing action": {restart: true, change: func(h *harness, _ *forge.Branch) {
			h.config.Branches.Action = config.ActionNotify
		}},
		"changing staleAfter": {restart: true, change: func(h *harness, _ *forge.Branch) {
			h.config.Branches.StaleAfter = 80 * days
		}},
		"changing notices": {restart: true, change: func(h *harness, _ *forge.Branch) {
			h.config.Branches.Notices = config.Notices{Durations: []config.Duration{40 * days}}
		}},
	}
	for name, test := range changes {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, daily)
			feature := branch("feature", epoch)
			alice := h.fake("alice", repository("1", "alice/one", feature))
			h.runDays(90, 99)
			before, found := h.countdown("1", "feature")
			if !found || len(before.Deliveries) != 1 {
				t.Fatalf("no countdown: %+v", before)
			}

			test.change(h, &feature)
			alice.SetSnapshot(repository("1", "alice/one", feature))
			h.run(at(101))

			after, found := h.countdown("1", "feature")
			switch {
			case !test.restart && found:
				t.Errorf("countdown kept: %+v", after)
			case test.restart && (!found || after.Due.Equal(before.Due) && after.Terms.Action == before.Terms.Action):
				t.Errorf("countdown not restarted: %v %+v", found, after)
			}
			h.runDays(102, 125)
			if len(alice.Mutations()) != 0 {
				t.Errorf("acted on the discarded countdown: %v", alice.Mutations())
			}
		})
	}
}

func TestS12ScheduleChangesOnlyMoveDueTimesLaterAndAreAnnounced(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	h.runDays(90, 92)

	const sunday, movedDue = 94, 122
	if at(sunday).Weekday() != time.Sunday || at(movedDue).Weekday() != time.Sunday {
		t.Fatal("the test days are not Sundays")
	}
	h.config.Schedule = "0 0 * * 0"
	expectLines(t, h.run(at(sunday)), "branch feature will be deleted at "+date(movedDue))
	expectLines(t, h.run(at(sunday+7)))

	h.config.Schedule = "0 12 * * *"
	noon := at(sunday + 8).Add(12 * time.Hour)
	expectLines(t, h.run(noon), "branch feature will be deleted at "+at(movedDue).Add(12*time.Hour).Format("2006-01-02 15:04 MST"))

	h.config.Schedule = daily
	expectLines(t, h.run(at(sunday+9)), "branch feature will be deleted at "+date(movedDue+1))
	state, _ := h.countdown("1", "feature")
	if !state.Due.Equal(at(movedDue + 1)) {
		t.Errorf("due %s", state.Due)
	}
	if len(alice.Mutations()) != 0 {
		t.Errorf("mutations %v", alice.Mutations())
	}
}

func TestEmptyNoticesActAtOnce(t *testing.T) {
	h := newHarness(t, daily)
	h.config.Branches.Notices = config.Notices{}
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))

	expectLines(t, h.run(at(90)), "deleted branch feature (was sha-feature)")
	if len(alice.Mutations()) != 1 {
		t.Errorf("mutations %v", alice.Mutations())
	}
}

func TestABranchRecreatedAfterDeletionGetsItsOwnClock(t *testing.T) {
	h := newHarness(t, daily)
	h.config.Branches.Notices = config.Notices{}
	recreated := branch("automation", epoch)
	recreated.HeadAuthor.IsBot = true
	alice := h.fake("alice", repository("1", "alice/one", recreated))
	h.runDays(1, 91)
	if len(alice.Mutations()) != 1 {
		t.Fatalf("mutations %v", alice.Mutations())
	}

	alice.SetSnapshot(repository("1", "alice/one", recreated))
	h.runDays(92, 100)

	if len(alice.Mutations()) != 1 {
		t.Errorf("a recreated branch inherited the old first-seen time: %v", alice.Mutations())
	}
}

func TestRecheckBeforeActingSeesNewActivity(t *testing.T) {
	h := newHarness(t, daily)
	feature := branch("feature", epoch)
	alice := h.fake("alice", repository("1", "alice/one", feature))
	h.runDays(90, 119)

	inspections := 0
	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodInspect {
			if inspections++; inspections == 2 {
				pushed := feature
				pushed.Pushes = []forge.Event{{Actor: forge.Actor{Login: "alice"}, At: at(120)}}
				alice.SetSnapshot(repository("1", "alice/one", pushed))
			}
		}
		return nil
	}
	h.run(at(120))

	if inspections != 2 || len(alice.Mutations()) != 0 {
		t.Fatalf("inspections %d, mutations %v", inspections, alice.Mutations())
	}
	if _, found := h.countdown("1", "feature"); found {
		t.Error("countdown kept for an active branch")
	}
	if got := h.audit(); len(got) != 0 {
		t.Errorf("audit: %v", got)
	}
}

func TestFailedRecheckTakesNoActionAndUsesNoCapSlot(t *testing.T) {
	h := newHarness(t, daily)
	h.config.MaxActionsPerRun = 1
	alice := h.fake("alice",
		repository("1", "alice/one", branch("first", epoch)),
		repository("2", "alice/two", branch("second", epoch)),
	)
	h.runDays(90, 119)

	inspections := 0
	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodInspect && call.Repository == "1" {
			if inspections++; inspections == 2 {
				return errors.New("recheck failed")
			}
		}
		return nil
	}
	h.run(at(120))

	if got := deleted(alice.Mutations()); !slices.Equal(got, []string{"second"}) {
		t.Errorf("deleted %v", got)
	}
	if _, found := h.countdown("1", "first"); !found || !h.result.Failed {
		t.Errorf("found %v, failed %v", found, h.result.Failed)
	}
}

func TestMovedTipIsNotAProblem(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	h.runDays(90, 119)

	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodDeleteBranch {
			return alice.MoveTip("1", "feature", "sha-moved")
		}
		return nil
	}
	lines := h.run(at(120))

	if h.result.Failed || len(lines) != 0 || len(alice.Mutations()) != 0 {
		t.Errorf("failed %v, lines %v, mutations %v", h.result.Failed, lines, alice.Mutations())
	}
	if _, found := h.countdown("1", "feature"); !found {
		t.Error("countdown dropped")
	}
	if got := h.audit(); !slices.Equal(got, []audited{{branch: "feature", tip: "sha-feature", result: "tip moved"}}) {
		t.Errorf("audit: %v", got)
	}
}

func TestUndeliveredNoticesAreRetriedAndNothingAdvances(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))

	h.apprise.answer(424)
	h.runDays(90, 125)
	state, found := h.countdown("1", "feature")
	if !found || !state.Due.IsZero() || len(state.Deliveries) != 0 || len(alice.Mutations()) != 0 || !h.result.Failed {
		t.Fatalf("state %+v, mutations %v, failed %v", state, alice.Mutations(), h.result.Failed)
	}

	h.apprise.answer(200)
	lines := h.run(at(126))
	if got := containing(lines, "could not be delivered"); len(got) != 1 {
		t.Errorf("delivery problem: %v", lines)
	}
	expectLines(t, containing(lines, "will be deleted"), "branch feature will be deleted at "+date(156))
	expectLines(t, h.run(at(127)))
}

func TestCompletedActionsAreRepeatedUntilDelivered(t *testing.T) {
	h := newHarness(t, daily)
	h.config.Branches.Notices = config.Notices{}
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))

	h.apprise.answer(500)
	h.runDays(90, 92)
	h.apprise.answer(200)
	lines := h.run(at(93))
	expectLines(t, containing(lines, "deleted branch"), "deleted branch feature (was sha-feature)")
	expectLines(t, h.run(at(94)))
	if len(alice.Mutations()) != 1 {
		t.Errorf("mutations %v", alice.Mutations())
	}
}

func TestStateFollowsItemsOnlyAsFarAsCompleteListingsShow(t *testing.T) {
	h := newHarness(t, daily, "alice", "bob")
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch), branch("other", epoch)))
	h.fake("bob", repository("2", "bob/two", branch("feature", epoch)))
	h.runDays(90, 91)

	empty := h.fake("alice")
	delete(h.forges, "bob")
	h.run(at(92))
	for _, name := range []string{"feature", "other"} {
		if _, found := h.countdown("1", name); !found {
			t.Fatalf("dropped %s although not every account was listed", name)
		}
	}

	h.forges["alice"] = alice
	h.fake("bob")
	alice.SetSnapshot(repository("1", "alice/one", branch("feature", epoch)))
	h.run(at(93))
	if _, found := h.countdown("1", "other"); found {
		t.Error("kept the state of a branch that is gone")
	}
	if _, found := h.countdown("2", "feature"); found {
		t.Error("kept the state of a repository that is gone")
	}
	if _, found := h.countdown("1", "feature"); !found {
		t.Error("dropped a listed branch")
	}
	if len(empty.Mutations()) != 0 {
		t.Errorf("mutations %v", empty.Mutations())
	}
}

func TestTransferredRepositoryKeepsItsCountdown(t *testing.T) {
	h := newHarness(t, daily, "alice", "bob")
	h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	bob := h.fake("bob")
	h.runDays(90, 100)
	before, _ := h.countdown("1", "feature")

	h.fake("alice")
	bob.SetSnapshot(repository("1", "bob/renamed", branch("feature", epoch)))
	h.run(at(101))

	after, found := h.countdown("1", "feature")
	if !found || !reflect.DeepEqual(before, after) {
		t.Errorf("found %v: %+v", found, after)
	}
}

func TestRepositoriesAreArchivedAfterTheirBranches(t *testing.T) {
	for _, action := range []config.Action{config.ActionArchive, config.ActionDelete} {
		t.Run(string(action), func(t *testing.T) {
			h := newHarness(t, daily)
			h.config.Repositories.StaleAfter = config.Duration(90 * day)
			h.config.Repositories.Action = action
			snapshot := repository("1", "alice/one", branch("feature", epoch))
			snapshot.Branches[0].HeadAuthoredAt = epoch
			alice := h.fake("alice", snapshot)

			lines := h.runDays(90, 119)
			past := map[config.Action]string{config.ActionArchive: "archived", config.ActionDelete: "deleted"}[action]
			if got := containing(lines, "repository will be "+past+" at "+date(120)); len(got) != 3 {
				t.Errorf("repository notices: %v", lines)
			}
			done := h.run(at(120))
			expectLines(t, done,
				"deleted branch feature (was sha-feature)",
				past+" repository",
			)
			methods := []fake.Method{}
			for _, call := range alice.Mutations() {
				methods = append(methods, call.Method)
			}
			want := []fake.Method{fake.MethodDeleteBranch, fake.MethodArchiveRepository}
			if action == config.ActionDelete {
				want[1] = fake.MethodDeleteRepository
			}
			if !slices.Equal(methods, want) {
				t.Errorf("mutations %v", methods)
			}
			expectLines(t, h.run(at(121)))
			if h.result.Failed {
				t.Errorf("problems after acting: %s", h.logs)
			}
		})
	}
}

func TestOpenPullRequestsBlockRepositoryActions(t *testing.T) {
	h := newHarness(t, daily)
	h.config.Repositories.Notices = config.Notices{}
	snapshot := repository("1", "alice/one")
	snapshot.Branches[0].HeadAuthoredAt = epoch
	snapshot.OpenPullRequests = 1
	alice := h.fake("alice", snapshot)

	h.run(at(400))

	if len(alice.Mutations()) != 0 || strings.Contains(h.logs.String(), `"status":"stale"`) {
		t.Errorf("mutations %v, logs %s", alice.Mutations(), h.logs)
	}
}
