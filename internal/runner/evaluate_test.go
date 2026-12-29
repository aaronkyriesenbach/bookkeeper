package runner_test

import (
	"slices"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/fake"
)

const matchingRules = `
branches: {notices: []}
repositories: {notices: []}
rules:
  - match: {fork: true}
    branches: {staleAfter: 180d}
    repositories: {staleAfter: 100d}
  - match: {visibility: private}
    branches: {staleAfter: 200d}
    repositories: {staleAfter: 150d}
  - match: {branch: "tmp/*"}
    branches: {staleAfter: 10d}
  - match: {branch: wip}
    branches: {action: notify}
`

func TestRulesMatchingForkVisibilityAndBranchDecideWhenToAct(t *testing.T) {
	h := newHarnessWith(t, daily, matchingRules)
	var snapshots []forge.Snapshot
	for id, name := range map[string]string{"1": "alice/source", "2": "alice/fork", "3": "alice/private"} {
		snapshot := repository(id, name, branch("feature", epoch), branch("tmp/x", epoch), branch("wip", epoch))
		snapshot.Repository.Fork = id == "2"
		if id == "3" {
			snapshot.Repository.Visibility = forge.VisibilityPrivate
		}
		snapshots = append(snapshots, snapshot)
	}
	for id, name := range map[string]string{"4": "alice/quiet", "5": "alice/quiet-fork", "6": "alice/quiet-private"} {
		snapshot := repository(id, name)
		snapshot.Branches[0].HeadAuthoredAt = epoch
		snapshot.Repository.Fork = id == "5"
		if id == "6" {
			snapshot.Repository.Visibility = forge.VisibilityPrivate
		}
		snapshots = append(snapshots, snapshot)
	}
	alice := h.fake("alice", snapshots...)

	seen := 0
	for _, step := range []struct {
		day  int
		want []string
	}{
		{day: 9},
		{day: 10, want: []string{"1 tmp/x", "2 tmp/x", "3 tmp/x"}},
		{day: 89},
		{day: 90, want: []string{"1 feature"}},
		{day: 100, want: []string{"5 repository"}},
		{day: 149},
		{day: 150, want: []string{"6 repository"}},
		{day: 179},
		{day: 180, want: []string{"2 feature"}},
		{day: 199},
		{day: 200, want: []string{"3 feature"}},
		{day: 364},
		{day: 365, want: []string{"4 repository"}},
	} {
		h.run(at(step.day))

		var acted []string
		for _, call := range alice.Mutations()[seen:] {
			subject := call.Branch
			if call.Method == fake.MethodArchiveRepository {
				subject = "repository"
			}
			acted = append(acted, string(call.Repository)+" "+subject)
		}
		seen = len(alice.Mutations())
		slices.Sort(acted)
		if !slices.Equal(acted, step.want) {
			t.Errorf("day %d: acted on %v, want %v", step.day, acted, step.want)
		}
	}
}

func TestLiveDryRunLiveNeverActsWithoutAFreshFloorNotice(t *testing.T) {
	for name, liveUntil := range map[string]int{"after the first notice": 100, "after the final notice": 119} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, daily)
			alice := h.fake("alice", repository("1", "alice/one", branch("feature", epoch)))
			h.runDays(90, liveUntil)

			h.config.DryRun = true
			expectLines(t, h.runDays(liveUntil+1, 150))
			if len(alice.Mutations()) != 0 {
				t.Fatalf("a dry run acted: %v", alice.Mutations())
			}

			h.config.DryRun = false
			lines := h.run(at(151))
			expectLines(t, containing(lines, "will be deleted"), "branch feature will be deleted at "+date(152))
			if len(alice.Mutations()) != 0 {
				t.Fatalf("acted without a fresh floor notice: %v", alice.Mutations())
			}

			h.run(at(152))
			if got := deleted(alice.Mutations()); !slices.Equal(got, []string{"feature"}) {
				t.Errorf("deleted %v", got)
			}
		})
	}
}
