package policy_test

import (
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/policy"
)

var now = time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC)

var (
	human     = forge.Actor{Login: "alice"}
	bot       = forge.Actor{Login: "renovate[bot]", IsBot: true}
	ignored   = forge.Actor{Login: "Release-Robot"}
	unmatched = forge.Actor{}
)

func daysAgo(days int) time.Time {
	return now.Add(-time.Duration(days) * 24 * time.Hour)
}

func event(actor forge.Actor, days int) forge.Event {
	return forge.Event{Actor: actor, At: daysAgo(days)}
}

func TestJudgeBranchActivity(t *testing.T) {
	tests := []struct {
		name          string
		branch        forge.Branch
		ignoredActors []string
		firstSeen     time.Time
		wantStatus    policy.Status
		wantLast      time.Time
	}{
		{
			name:       "head commit counts from its author date",
			branch:     forge.Branch{HeadAuthor: human, HeadAuthoredAt: daysAgo(10)},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(10),
		},
		{
			name: "human push is newer than head commit",
			branch: forge.Branch{
				HeadAuthor:     human,
				HeadAuthoredAt: daysAgo(200),
				Pushes:         []forge.Event{event(human, 150), event(human, 5)},
			},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(5),
		},
		{
			name: "human creation counts",
			branch: forge.Branch{
				HeadAuthor:     human,
				HeadAuthoredAt: daysAgo(400),
				Creations:      []forge.Event{event(human, 3)},
			},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(3),
		},
		{
			name: "P1 bot pushes, commits and creations never count",
			branch: forge.Branch{
				HeadAuthor:     bot,
				HeadAuthoredAt: daysAgo(1),
				Pushes:         []forge.Event{event(bot, 1), event(human, 100)},
				Creations:      []forge.Event{event(bot, 2)},
			},
			wantStatus: policy.StatusStale,
			wantLast:   daysAgo(100),
		},
		{
			name: "P1 ignored actors are bots whatever the case",
			branch: forge.Branch{
				HeadAuthor:     ignored,
				HeadAuthoredAt: daysAgo(1),
				Pushes:         []forge.Event{event(ignored, 1), event(human, 95)},
			},
			ignoredActors: []string{"release-robot"},
			wantStatus:    policy.StatusStale,
			wantLast:      daysAgo(95),
		},
		{
			name:          "P1 unmatched authors count as human",
			branch:        forge.Branch{HeadAuthor: unmatched, HeadAuthoredAt: daysAgo(2)},
			ignoredActors: []string{""},
			wantStatus:    policy.StatusActive,
			wantLast:      daysAgo(2),
		},
		{
			name:       "future dates count as now",
			branch:     forge.Branch{HeadAuthor: human, HeadAuthoredAt: daysAgo(-400)},
			wantStatus: policy.StatusActive,
			wantLast:   now,
		},
		{
			name:       "exactly staleAfter old is stale",
			branch:     forge.Branch{HeadAuthor: human, HeadAuthoredAt: daysAgo(90)},
			wantStatus: policy.StatusStale,
			wantLast:   daysAgo(90),
		},
		{
			name:       "just under staleAfter is active",
			branch:     forge.Branch{HeadAuthor: human, HeadAuthoredAt: daysAgo(90).Add(time.Second)},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(90).Add(time.Second),
		},
		{
			name:       "no activity and not first seen is unstarted",
			branch:     forge.Branch{HeadAuthor: bot, HeadAuthoredAt: daysAgo(500)},
			wantStatus: policy.StatusUnstarted,
		},
		{
			name:       "unknown head date is no activity",
			branch:     forge.Branch{HeadAuthor: human},
			wantStatus: policy.StatusUnstarted,
		},
		{
			name:       "no activity counts from first seen",
			branch:     forge.Branch{HeadAuthor: bot, HeadAuthoredAt: daysAgo(500)},
			firstSeen:  daysAgo(91),
			wantStatus: policy.StatusStale,
			wantLast:   daysAgo(91),
		},
		{
			name:       "recently first seen is active",
			branch:     forge.Branch{},
			firstSeen:  daysAgo(1),
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(1),
		},
		{
			name:       "first seen is not used when there is activity",
			branch:     forge.Branch{HeadAuthor: human, HeadAuthoredAt: daysAgo(100)},
			firstSeen:  daysAgo(1),
			wantStatus: policy.StatusStale,
			wantLast:   daysAgo(100),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			branch := test.branch
			branch.Name = "topic"
			branch.Tip = "abc123"
			branch.Merged.ContainedInDefault = true

			input := policy.Input{Now: now, IgnoredActors: test.ignoredActors}
			got := policy.JudgeBranch(input, branch, branchSettings(), test.firstSeen)

			want := policy.Verdict{Status: test.wantStatus, LastActivity: test.wantLast, Tip: "abc123"}
			if got != want {
				t.Errorf("JudgeBranch() = %+v, want %+v", got, want)
			}
		})
	}
}

func TestJudgeRepositoryActivity(t *testing.T) {
	staleBranch := forge.Branch{Name: "main", Tip: "aaa", Default: true, HeadAuthor: human, HeadAuthoredAt: daysAgo(900)}
	tests := []struct {
		name       string
		snapshot   forge.Snapshot
		ignore     []string
		bots       []string
		firstSeen  time.Time
		wantStatus policy.Status
		wantLast   time.Time
	}{
		{
			name: "P2 recent human commit on a side branch",
			snapshot: forge.Snapshot{
				Repository: forge.Repository{CreatedAt: daysAgo(1000), Creator: &human},
				Branches: []forge.Branch{
					staleBranch,
					{Name: "side", HeadAuthor: human, HeadAuthoredAt: daysAgo(20)},
				},
			},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(20),
		},
		{
			name:   "protected and ignored branches still count",
			ignore: []string{"release/*"},
			snapshot: forge.Snapshot{
				Branches: []forge.Branch{
					staleBranch,
					{Name: "release/1", Protected: true, Pushes: []forge.Event{event(human, 7)}},
				},
			},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(7),
		},
		{
			name: "human issue or pull request event",
			snapshot: forge.Snapshot{
				Branches:                  []forge.Branch{staleBranch},
				IssueAndPullRequestEvents: []forge.Event{event(bot, 1), event(human, 30)},
			},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(30),
		},
		{
			name: "human work on a branch that no longer exists",
			snapshot: forge.Snapshot{
				Branches:            []forge.Branch{staleBranch},
				DeletedBranchEvents: []forge.Event{event(human, 12), event(human, 300)},
			},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(12),
		},
		{
			name: "bots and ignored actors on a branch that no longer exists",
			snapshot: forge.Snapshot{
				Branches:            []forge.Branch{staleBranch},
				DeletedBranchEvents: []forge.Event{event(bot, 1), event(ignored, 2)},
			},
			bots:       []string{"release-robot"},
			wantStatus: policy.StatusStale,
			wantLast:   daysAgo(900),
		},
		{
			name: "human creation of the repository",
			snapshot: forge.Snapshot{
				Repository: forge.Repository{CreatedAt: daysAgo(40), Creator: &human},
				Branches:   []forge.Branch{staleBranch},
			},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(40),
		},
		{
			name: "bot creation does not count",
			snapshot: forge.Snapshot{
				Repository: forge.Repository{CreatedAt: daysAgo(40), Creator: &bot},
				Branches:   []forge.Branch{staleBranch},
			},
			wantStatus: policy.StatusStale,
			wantLast:   daysAgo(900),
		},
		{
			name: "a creator the forge does not name counts as human",
			snapshot: forge.Snapshot{
				Repository: forge.Repository{CreatedAt: daysAgo(40)},
				Branches:   []forge.Branch{staleBranch},
			},
			bots:       []string{""},
			wantStatus: policy.StatusActive,
			wantLast:   daysAgo(40),
		},
		{
			name:       "no activity counts from first seen",
			snapshot:   forge.Snapshot{},
			firstSeen:  daysAgo(365),
			wantStatus: policy.StatusStale,
			wantLast:   daysAgo(365),
		},
		{
			name: "future events count as now",
			snapshot: forge.Snapshot{
				IssueAndPullRequestEvents: []forge.Event{event(human, -10)},
			},
			wantStatus: policy.StatusActive,
			wantLast:   now,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := policy.Input{Snapshot: test.snapshot, Now: now, IgnoredActors: test.bots}
			input.RepositoryConfig.Branches.Ignore = test.ignore
			got := policy.JudgeRepository(input, repositorySettings(), test.firstSeen)

			want := policy.Verdict{Status: test.wantStatus, LastActivity: test.wantLast}
			if got != want {
				t.Errorf("JudgeRepository() = %+v, want %+v", got, want)
			}
		})
	}
}
