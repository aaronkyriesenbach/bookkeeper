package runner_test

import (
	"slices"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/fake"
)

func TestATipThatMovedSinceTheRunStartedIsNotDeletedThisRun(t *testing.T) {
	h := newHarness(t, daily)
	h.config.Branches.IncludeUnmerged = true
	feature := branch("feature", epoch)
	feature.Pushes = []forge.Event{{Actor: forge.Actor{Login: "alice"}, At: epoch}}
	alice := h.fake("alice", repository("1", "alice/one", feature))
	h.runDays(90, 119)

	alice.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodInspectBranch {
			pushed := feature
			pushed.Tip = "sha-bot"
			pushed.HeadAuthor = forge.Actor{Login: "renovate", IsBot: true}
			pushed.HeadAuthoredAt = at(120)
			alice.SetSnapshot(repository("1", "alice/one", pushed))
		}
		return nil
	}
	lines := h.run(at(120))

	if h.result.Failed || len(lines) != 0 || len(alice.Mutations()) != 0 {
		t.Fatalf("failed %v, lines %v, mutations %v", h.result.Failed, lines, alice.Mutations())
	}
	state, found := h.countdown("1", "feature")
	if !found || !state.Due.Equal(at(120)) {
		t.Fatalf("countdown lost: found %v, %+v", found, state)
	}
	if got := h.audit(); len(got) != 0 {
		t.Errorf("audit: %v", got)
	}

	alice.Intercept = nil
	h.run(at(121))
	want := []fake.Call{{Method: fake.MethodDeleteBranch, Repository: "1", Branch: "feature", Tip: "sha-bot"}}
	if got := alice.Mutations(); !slices.Equal(got, want) {
		t.Errorf("mutations %v, want %v", got, want)
	}
}

func TestARepositoryThatChangedSinceItsRecheckIsNotAProblem(t *testing.T) {
	for action, method := range map[config.Action]fake.Method{
		config.ActionArchive: fake.MethodArchiveRepository,
		config.ActionDelete:  fake.MethodDeleteRepository,
	} {
		t.Run(string(action), func(t *testing.T) {
			h := newHarness(t, daily)
			h.config.Repositories.Action = action
			h.config.Repositories.Notices = config.Notices{}
			h.config.Repositories.StaleAfter = config.Duration(90 * day)
			snapshot := repository("1", "alice/one")
			snapshot.Branches[0].HeadAuthoredAt = epoch
			snapshot.Repository.Revision = "evaluated"
			alice := h.fake("alice", snapshot)
			alice.Intercept = func(call fake.Call) error {
				if call.Method == method {
					changed := snapshot
					changed.Repository.Revision = "changed"
					alice.SetSnapshot(changed)
				}
				return nil
			}

			lines := h.run(at(90))

			if h.result.Failed || len(lines) != 0 || len(alice.Mutations()) != 0 {
				t.Errorf("failed %v, lines %v, mutations %v", h.result.Failed, lines, alice.Mutations())
			}
			if _, found := h.countdown("1", ""); !found {
				t.Error("countdown dropped")
			}
			if got := h.audit(); !slices.Equal(got, []audited{{result: "not done"}}) {
				t.Errorf("audit: %v", got)
			}

			alice.Intercept = nil
			h.run(at(91))
			if got := alice.Mutations(); len(got) != 1 || got[0].Method != method {
				t.Errorf("mutations %v", got)
			}
		})
	}
}
