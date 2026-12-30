package runner_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/fake"
)

func TestEveryActionRereadsTheRepository(t *testing.T) {
	changes := map[string]func(snapshot *forge.Snapshot, second *forge.Branch){
		"pull request opened": func(_ *forge.Snapshot, second *forge.Branch) { second.OpenPullRequestHead = true },
		"protection added":    func(_ *forge.Snapshot, second *forge.Branch) { second.Protected = true },
		"ignore topic added": func(snapshot *forge.Snapshot, _ *forge.Branch) {
			snapshot.Repository.Topics = []string{"bookkeeper-ignore"}
		},
		"ignore file added": func(snapshot *forge.Snapshot, _ *forge.Branch) {
			snapshot.Files = []forge.RepositoryFile{{Name: forge.RepositoryFileName, Content: []byte("ignore: true")}}
		},
		"repository archived": func(snapshot *forge.Snapshot, _ *forge.Branch) { snapshot.Repository.Archived = true },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, daily)
			first, second := branch("first", epoch), branch("second", epoch)
			alice := h.fake("alice", repository("1", "alice/one", first, second))
			h.runDays(90, 119)
			alice.Intercept = func(call fake.Call) error {
				if call.Method == fake.MethodDeleteBranch && call.Branch == "first" {
					changed := second
					snapshot := repository("1", "alice/one")
					change(&snapshot, &changed)
					snapshot.Branches = append(snapshot.Branches, first, changed)
					alice.SetSnapshot(snapshot)
				}
				return nil
			}

			h.run(at(120))

			if got := deleted(alice.Mutations()); !slices.Equal(got, []string{"first"}) {
				t.Errorf("deleted %v", got)
			}
		})
	}
}

func TestBranchRechecksReadOnlyTheBranchAndRepositoryActionsTheWholeRepository(t *testing.T) {
	h := newHarness(t, daily)
	h.config.Branches.Notices = config.Notices{}
	h.config.Repositories.Notices = config.Notices{}
	h.config.Repositories.StaleAfter = config.Duration(90 * day)
	snapshot := repository("1", "alice/one", branch("first", epoch), branch("second", epoch))
	snapshot.Branches[0].HeadAuthoredAt = epoch
	alice := h.fake("alice", snapshot)
	var calls []string
	alice.Intercept = func(call fake.Call) error {
		calls = append(calls, strings.TrimSpace(string(call.Method)+" "+call.Branch))
		return nil
	}

	h.run(at(90))

	want := []string{
		"Repositories", "Inspect",
		"InspectBranch first", "DeleteBranch first",
		"InspectBranch second", "DeleteBranch second",
		"Inspect", "ArchiveRepository",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
}

type unanswered struct {
	*fake.Forge
}

var errTimedOut = errors.New("the request timed out")

func (u unanswered) DeleteBranch(ctx context.Context, repo forge.Repository, target forge.Branch) error {
	return errors.Join(u.Forge.DeleteBranch(ctx, repo, target), errTimedOut)
}

func (u unanswered) ArchiveRepository(ctx context.Context, repo forge.Repository) error {
	return errors.Join(u.Forge.ArchiveRepository(ctx, repo), errTimedOut)
}

func (u unanswered) DeleteRepository(ctx context.Context, repo forge.Repository) error {
	return errors.Join(u.Forge.DeleteRepository(ctx, repo), errTimedOut)
}

type answerLost struct {
	name     string
	action   config.Action
	branches []forge.Branch
	mutation fake.Method
	check    fake.Method
	item     string
	line     string
}

func answersLost() []answerLost {
	return []answerLost{
		{
			name: "branch deleted", action: config.ActionNotify, branches: []forge.Branch{branch("feature", epoch)},
			mutation: fake.MethodDeleteBranch, check: fake.MethodInspectBranch,
			item: "feature", line: "deleted branch feature (was sha-feature)",
		},
		{
			name: "repository archived", action: config.ActionArchive,
			mutation: fake.MethodArchiveRepository, check: fake.MethodRepositories, line: "archived repository",
		},
		{
			name: "repository deleted", action: config.ActionDelete,
			mutation: fake.MethodDeleteRepository, check: fake.MethodRepositories, line: "deleted repository",
		},
	}
}

func (test answerLost) prepare(t *testing.T) (*harness, *fake.Forge) {
	t.Helper()
	h := newHarness(t, daily)
	h.config.Branches.Notices = config.Notices{}
	h.config.Repositories.Notices = config.Notices{}
	h.config.Repositories.StaleAfter = config.Duration(90 * day)
	h.config.Repositories.Action = test.action
	snapshot := repository("1", "alice/one", test.branches...)
	if test.action != config.ActionNotify {
		snapshot.Branches[0].HeadAuthoredAt = epoch
	}
	alice := h.fake("alice", snapshot)
	h.forges["alice"] = unanswered{alice}
	return h, alice
}

func TestAnActionThatHappenedDespiteAnErrorIsRecordedDone(t *testing.T) {
	for _, test := range answersLost() {
		t.Run(test.name, func(t *testing.T) {
			h, alice := test.prepare(t)

			lines := h.run(at(90))

			expectLines(t, containing(lines, test.line), test.line)
			if got := containing(lines, "could not"); len(got) != 0 || h.result.Failed {
				t.Errorf("failed %v, problems %v", h.result.Failed, got)
			}
			if got := h.audit(); len(got) != 1 || got[0].branch != test.item || got[0].result != "done" {
				t.Errorf("audit: %v", got)
			}
			if len(alice.Mutations()) != 1 {
				t.Errorf("mutations %v", alice.Mutations())
			}
		})
	}
}

func TestAnActionThatCannotBeCheckedStaysUnresolvedUntilRecovery(t *testing.T) {
	for _, test := range answersLost() {
		t.Run(test.name, func(t *testing.T) {
			h, alice := test.prepare(t)
			attempted := false
			alice.Intercept = func(call fake.Call) error {
				if attempted && call.Method == test.check {
					return errors.New("the check failed")
				}
				attempted = attempted || call.Method == test.mutation
				return nil
			}

			lines := h.run(at(90))

			if got := containing(lines, test.line); len(got) != 0 {
				t.Errorf("listed as completed: %v", got)
			}
			if got := containing(lines, "the request timed out"); len(got) != 1 || !h.result.Failed {
				t.Errorf("failed %v, lines %v", h.result.Failed, lines)
			}
			if got := h.audit(); len(got) != 1 || got[0].result != "" {
				t.Fatalf("audit: %v", got)
			}

			alice.Intercept = nil
			expectLines(t, containing(h.run(at(91)), test.line), test.line)
			if got := h.audit(); len(got) != 1 || got[0].result != "done" {
				t.Errorf("audit: %v", got)
			}
			if len(alice.Mutations()) != 1 || h.result.Failed {
				t.Errorf("mutations %v, failed %v", alice.Mutations(), h.result.Failed)
			}
		})
	}
}

func TestAnUnresolvedActionIsNotAttemptedAgain(t *testing.T) {
	h := newHarness(t, daily)
	h.config.Branches.Notices = config.Notices{}
	alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
	attempts := 0
	alice.Intercept = func(call fake.Call) error {
		switch {
		case call.Method == fake.MethodDeleteBranch:
			attempts++
			return errTimedOut
		case call.Method == fake.MethodInspectBranch && attempts > 0:
			return errors.New("the check failed")
		}
		return nil
	}
	h.run(at(90))

	inspections := 0
	alice.Intercept = func(call fake.Call) error {
		switch call.Method {
		case fake.MethodDeleteBranch:
			attempts++
		case fake.MethodInspectBranch:
			if inspections++; inspections == 1 {
				return errors.New("still unreadable")
			}
		case fake.MethodRepositories, fake.MethodInspect, fake.MethodArchiveRepository, fake.MethodDeleteRepository:
		}
		return nil
	}
	h.run(at(91))

	if attempts != 1 {
		t.Errorf("attempts %d", attempts)
	}
	if got := h.audit(); !slices.Equal(got, []audited{{branch: "feature", tip: "sha-feature"}}) {
		t.Errorf("audit: %v", got)
	}
}
