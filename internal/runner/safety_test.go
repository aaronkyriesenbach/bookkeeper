package runner_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/fake"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

func numbered(prefix string, count, activityDay int) []forge.Branch {
	var branches []forge.Branch
	for number := range count {
		branches = append(branches, branch(fmt.Sprintf("%s-%03d", prefix, number), at(activityDay)))
	}
	return branches
}

func TestS8CapTakesOldestFirstAndAnnouncesQueuedOnce(t *testing.T) {
	h := newHarness(t, daily)
	branches := append(numbered("newer", 100, 3), numbered("older", 100, 0)...)
	alice := h.fake("alice", repository("1", "alice/one", branches...))

	var lines []string
	done := 0
	for _, number := range []int{90, 93, 113, 116, 119, 120, 121, 122, 123, 124, 125, 126, 127, 128, 129, 130} {
		lines = append(lines, h.run(at(number))...)
		acted := len(alice.Mutations()) - done
		done += acted
		if acted > 20 {
			t.Fatalf("day %d: %d actions", number, acted)
		}
		if h.result.Failed {
			t.Fatalf("day %d: %s", number, h.logs)
		}
	}

	names := deleted(alice.Mutations())
	if len(names) != 200 {
		t.Fatalf("deleted %d", len(names))
	}
	for index, name := range names {
		if older := strings.HasPrefix(name, "older"); older != (index < 100) {
			t.Fatalf("action %d was %s: not oldest first", index, name)
		}
	}
	queued := containing(lines, "is queued")
	slices.Sort(queued)
	if len(queued) != 180 || len(slices.Compact(queued)) != 180 {
		t.Errorf("queued announced %d times", len(queued))
	}
	for prefix, due := range map[string]int{"older": 120, "newer": 123} {
		subject := "branch " + prefix + "-099 will be deleted"
		notices := containing(lines, subject)
		if len(notices) != 3 || len(containing(notices, date(due))) != 3 {
			t.Errorf("%s: due time moved or notice repeated: %v", prefix, notices)
		}
	}
}

func TestCapWithExpiry(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", numbered("feature", 50, 0)...))
	h.runDays(90, 120)
	if got := len(alice.Mutations()); got != 20 {
		t.Fatalf("deleted %d", got)
	}

	lines := h.run(at(130))
	if got := len(alice.Mutations()); got != 20 {
		t.Fatalf("acted on expired quotes: %d", got)
	}
	if got := len(containing(lines, "will be deleted at "+date(131))); got != 30 {
		t.Errorf("announced again: %d", got)
	}
	if got := len(containing(lines, "passed without the action")); got != 30 || !h.result.Failed {
		t.Errorf("expiry problems %d, failed %v", got, h.result.Failed)
	}

	h.run(at(131))
	if got := len(alice.Mutations()); got != 40 {
		t.Fatalf("deleted %d", got)
	}
	lines = h.run(at(132))
	if got := len(alice.Mutations()); got != 50 || h.result.Failed {
		t.Errorf("held items must not expire: deleted %d, failed %v", got, h.result.Failed)
	}
	expectLines(t, containing(lines, "will be deleted"))
}

func TestS13AlwaysFailingActionsDoNotStarveOthers(t *testing.T) {
	h := newHarness(t, daily)
	h.config.MaxActionsPerRun = 5
	alice := h.fake("alice", repository("1", "alice/one", append(numbered("bad", 5, 0), numbered("good", 7, 0)...)...))
	h.runDays(90, 119)
	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodDeleteBranch && strings.HasPrefix(call.Branch, "bad") {
			return errors.New("the forge says no")
		}
		return nil
	}

	lines := h.run(at(120))
	if len(alice.Mutations()) != 0 || !h.result.Failed || len(containing(lines, "the forge says no")) != 5 {
		t.Fatalf("mutations %v, lines %v", alice.Mutations(), lines)
	}
	if got := containing(lines, "(at sha-bad-000)"); len(got) != 1 {
		t.Errorf("failure does not name the commit: %v", lines)
	}
	lines = h.run(at(121))
	lines = append(lines, h.run(at(122))...)

	if got := len(deleted(alice.Mutations())); got != 7 {
		t.Errorf("deleted %d of 7", got)
	}
	if got := containing(lines, "the forge says no"); len(got) != 0 {
		t.Errorf("persistent problem repeated: %v", got)
	}
}

func TestR1OneFailingAccountDoesNotStopTheOthers(t *testing.T) {
	h := newHarness(t, daily, "alice", "bob")
	bob := h.fake("bob", repository("2", "bob/two", branch("feature", epoch)))

	lines := h.run(at(90))
	if !h.result.Failed || len(containing(lines, "account alice could not be read")) != 1 {
		t.Errorf("failed %v, lines %v", h.result.Failed, lines)
	}
	expectLines(t, containing(lines, "will be deleted"), "branch feature will be deleted at "+date(120))

	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodRepositories {
			return errors.New("listing failed")
		}
		return nil
	}
	h.runDays(91, 120)
	if got := deleted(bob.Mutations()); !slices.Equal(got, []string{"feature"}) {
		t.Errorf("deleted %v", got)
	}
}

func TestR3APersistentProblemAppearsInOneDigest(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one"))
	failing := func(call fake.Call) error {
		if call.Method == fake.MethodInspect {
			return errors.New("the read failed")
		}
		return nil
	}

	alice.Intercept = failing
	if got := containing(h.runDays(1, 5), "the read failed"); len(got) != 1 || !h.result.Failed {
		t.Errorf("reported %d times, failed %v", len(got), h.result.Failed)
	}
	alice.Intercept = nil
	expectLines(t, h.runDays(6, 7))
	if h.result.Failed {
		t.Error("cleared problem still fails the run")
	}
	alice.Intercept = failing
	if got := containing(h.runDays(8, 9), "the read failed"); len(got) != 1 {
		t.Errorf("recurrence reported %d times", len(got))
	}
}

func TestR4EveryDeletedSHAIsInTheStateDatabase(t *testing.T) {
	h := newHarness(t, daily)
	h.config.Branches.Notices = config.Notices{}
	alice := h.fake("alice", repository("1", "alice/one", numbered("feature", 7, 0)...))

	h.run(at(90))

	recorded := map[string]string{}
	for _, action := range h.audit() {
		if action.result == "done" {
			recorded[action.branch] = action.tip
		}
	}
	if len(alice.Mutations()) != 7 {
		t.Fatalf("mutations %v", alice.Mutations())
	}
	for _, call := range alice.Mutations() {
		if recorded[call.Branch] != call.Tip {
			t.Errorf("%s: recorded %q, deleted %q", call.Branch, recorded[call.Branch], call.Tip)
		}
	}
}

type crashing struct {
	*fake.Forge
	afterActing bool
}

func (c crashing) DeleteBranch(ctx context.Context, repo forge.Repository, target forge.Branch) error {
	if c.afterActing {
		if err := c.Forge.DeleteBranch(ctx, repo, target); err != nil {
			return err
		}
	}
	panic("crash")
}

func (h *harness) crash(number int) {
	h.t.Helper()
	defer func() {
		if recovered := recover(); recovered != "crash" {
			h.t.Fatalf("recovered %v", recovered)
		}
	}()
	h.run(at(number))
}

func TestR2CrashAfterActingIsResolvedAndNotRepeated(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	h.runDays(90, 119)

	h.forges["alice"] = crashing{Forge: alice, afterActing: true}
	h.crash(120)
	if got := h.audit(); !slices.Equal(got, []audited{{branch: "feature", tip: "sha-feature"}}) {
		t.Fatalf("intent was not recorded first: %v", got)
	}

	h.forges["alice"] = alice
	expectLines(t, h.run(at(121)), "deleted branch feature (was sha-feature)")
	if got := h.audit(); !slices.Equal(got, []audited{{branch: "feature", tip: "sha-feature", result: "done"}}) {
		t.Errorf("audit: %v", got)
	}
	if len(alice.Mutations()) != 1 || h.result.Failed {
		t.Errorf("mutations %v, failed %v", alice.Mutations(), h.result.Failed)
	}
}

func TestR2CrashBeforeActingIsRetried(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	h.runDays(90, 119)

	h.forges["alice"] = crashing{Forge: alice}
	h.crash(120)
	h.forges["alice"] = alice
	h.run(at(121))

	want := []audited{
		{branch: "feature", tip: "sha-feature", result: "not done"},
		{branch: "feature", tip: "sha-feature", result: "done"},
	}
	if got := h.audit(); !slices.Equal(got, want) {
		t.Errorf("audit: %v", got)
	}
}

func TestR2UnreadableRepositoryLeavesTheIntentAndBlocksAnotherAttempt(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	h.runDays(90, 119)
	h.forges["alice"] = crashing{Forge: alice}
	h.crash(120)

	h.forges["alice"] = alice
	inspections := 0
	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodInspectBranch {
			if inspections++; inspections == 1 {
				return errors.New("unreadable")
			}
		}
		return nil
	}
	h.run(at(121))

	if len(alice.Mutations()) != 0 {
		t.Errorf("acted with an unresolved intent: %v", alice.Mutations())
	}
	if got := h.audit(); !slices.Equal(got, []audited{{branch: "feature", tip: "sha-feature"}}) {
		t.Errorf("audit: %v", got)
	}
}

func TestR2RepositoryGoneWithAnUnresolvedBranchDeletionIsReported(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	h.runDays(90, 119)
	h.forges["alice"] = crashing{Forge: alice}
	h.crash(120)

	h.fake("alice")
	lines := h.run(at(121))

	if got := containing(lines, "unknown outcome"); len(got) != 1 || !strings.Contains(got[0], "sha-feature") || !h.result.Failed {
		t.Errorf("lines %v, failed %v", lines, h.result.Failed)
	}
	expectLines(t, h.run(at(122)))
}

func TestShutdownFinishesTheActionInFlightAndStartsNoOther(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("first", epoch), branch("second", epoch)))
	h.runDays(90, 119)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodDeleteBranch {
			cancel()
		}
		return nil
	}
	_, err := h.runner(at(120)).Run(ctx)

	if !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if got := deleted(alice.Mutations()); !slices.Equal(got, []string{"first"}) {
		t.Errorf("deleted %v", got)
	}
	if got := h.audit(); !slices.Equal(got, []audited{{branch: "first", tip: "sha-first", result: "done"}}) {
		t.Errorf("audit: %v", got)
	}
}

func TestDryRunWritesAndSendsNothing(t *testing.T) {
	h := newHarness(t, daily)
	h.config.MaxActionsPerRun = 1
	ignored := repository("2", "alice/ignored", branch("feature", epoch))
	ignored.Repository.Topics = []string{"bookkeeper-ignore"}
	unstarted := branch("unstarted", epoch)
	unstarted.HeadAuthor.IsBot = true
	alice := h.fake("alice", repository("1", "alice/one", branch("first", epoch), branch("second", epoch)), ignored)
	h.runDays(90, 119)
	alice.SetSnapshot(repository("1", "alice/one",
		branch("first", epoch), branch("second", epoch), branch("late", at(20)), unstarted))
	before := h.stateBytes()
	h.config.DryRun = true

	lines := h.run(at(120))

	expectLines(t, lines)
	if len(alice.Mutations()) != 0 {
		t.Errorf("mutations %v", alice.Mutations())
	}
	if string(h.stateBytes()) != string(before) {
		t.Error("state file changed")
	}
	for _, want := range []string{
		`"msg":"dry run: would act","repository":"alice/one","branch":"first"`,
		`"msg":"dry run: would be queued","repository":"alice/one","branch":"second"`,
		`"msg":"notice due","repository":"alice/one","branch":"late"`,
		`"branch":"unstarted","status":"unstarted"`,
		`"repository":"alice/ignored","branch":"","status":"ignored","reason":"repository has the bookkeeper-ignore topic"`,
	} {
		if !strings.Contains(h.logs.String(), want) {
			t.Errorf("log lacks %s:\n%s", want, h.logs)
		}
	}
}

func TestDryRunCreatesNoStateFile(t *testing.T) {
	h := newHarness(t, daily)
	h.config.DryRun = true
	h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))

	h.run(at(90))

	for _, path := range []string{h.config.StateFile, h.config.StateFile + ".lock"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestLockedStateStopsTheRunBeforeAnyRead(t *testing.T) {
	h := newHarness(t, daily)
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	held, err := store.Open(h.config.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	alice.Intercept = func(call fake.Call) error {
		t.Errorf("forge called: %v", call)
		return nil
	}

	result, err := h.runner(at(90)).Run(context.Background())

	if !errors.Is(err, store.ErrLocked) || !result.Failed {
		t.Errorf("result %+v, err %v", result, err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
}
