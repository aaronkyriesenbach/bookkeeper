package policy_test

import (
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/policy"
)

const day = config.Duration(24 * time.Hour)

func branchSettings() config.BranchSettings {
	return config.BranchSettings{StaleAfter: 90 * day, Action: config.ActionDelete}
}

func repositorySettings() config.RepositorySettings {
	return config.RepositorySettings{StaleAfter: 365 * day, Action: config.ActionArchive, BlockOnOpenPRs: true}
}

func mergedStaleBranch() forge.Branch {
	return forge.Branch{
		Name:           "feature/login",
		Tip:            "abc123",
		HeadAuthor:     human,
		HeadAuthoredAt: daysAgo(100),
		Merged:         forge.MergeStatus{ContainedInDefault: true},
	}
}

func staleSnapshot() forge.Snapshot {
	return forge.Snapshot{
		Repository: forge.Repository{
			DefaultBranch: "main", Visibility: forge.VisibilityPublic, CreatedAt: daysAgo(900), Creator: &human,
		},
		Branches: []forge.Branch{
			{Name: "main", Default: true, HeadAuthor: human, HeadAuthoredAt: daysAgo(500)},
		},
	}
}

func TestJudgeBranchEligibility(t *testing.T) {
	tests := []struct {
		name       string
		change     func(*policy.Input, *forge.Branch, *config.BranchSettings)
		wantStatus policy.Status
		wantReason policy.Reason
	}{
		{
			name:       "merged stale branch",
			change:     func(*policy.Input, *forge.Branch, *config.BranchSettings) {},
			wantStatus: policy.StatusStale,
		},
		{
			name: "default branch",
			change: func(_ *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				b.Default = true
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonDefaultBranch,
		},
		{
			name: "branch named as the repository default",
			change: func(_ *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				b.Name = "main"
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonDefaultBranch,
		},
		{
			name: "P4 protected branch",
			change: func(_ *policy.Input, b *forge.Branch, s *config.BranchSettings) {
				b.Protected = true
				s.IncludeUnmerged = true
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonProtectedBranch,
		},
		{
			name: "head of an open pull request",
			change: func(_ *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				b.OpenPullRequestHead = true
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonOpenPullRequestHead,
		},
		{
			name: "base of an open pull request",
			change: func(_ *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				b.OpenPullRequestBase = true
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonOpenPullRequestBase,
		},
		{
			name: "archived repository",
			change: func(in *policy.Input, _ *forge.Branch, _ *config.BranchSettings) {
				in.Snapshot.Repository.Archived = true
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonArchived,
		},
		{
			name: "P3 unmerged, such as merged only into a feature branch",
			change: func(_ *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				b.Merged = forge.MergeStatus{}
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonUnmerged,
		},
		{
			name: "P3 squash merged into default",
			change: func(_ *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				b.Merged = forge.MergeStatus{HeadOfPullRequestMergedIntoDefault: true}
			},
			wantStatus: policy.StatusStale,
		},
		{
			name: "fork merged into the upstream default",
			change: func(in *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				in.Snapshot.Repository.Fork = true
				b.Merged = forge.MergeStatus{HeadOfPullRequestMergedIntoUpstreamDefault: true}
			},
			wantStatus: policy.StatusStale,
		},
		{
			name: "upstream merge means nothing outside a fork",
			change: func(_ *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				b.Merged = forge.MergeStatus{HeadOfPullRequestMergedIntoUpstreamDefault: true}
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonUnmerged,
		},
		{
			name: "includeUnmerged admits unmerged branches",
			change: func(_ *policy.Input, b *forge.Branch, s *config.BranchSettings) {
				b.Merged = forge.MergeStatus{}
				s.IncludeUnmerged = true
			},
			wantStatus: policy.StatusStale,
		},
		{
			name: "central or rule ignore pattern",
			change: func(_ *policy.Input, _ *forge.Branch, s *config.BranchSettings) {
				s.Ignore = []string{"release/*", "feature/*"}
			},
			wantStatus: policy.StatusIgnored,
			wantReason: policy.ReasonIgnorePattern,
		},
		{
			name: "repository file ignore pattern",
			change: func(in *policy.Input, _ *forge.Branch, _ *config.BranchSettings) {
				in.RepositoryConfig.Branches.Ignore = []string{"feature/*"}
			},
			wantStatus: policy.StatusIgnored,
			wantReason: policy.ReasonIgnorePattern,
		},
		{
			name: "ignore pattern does not cross a slash",
			change: func(_ *policy.Input, b *forge.Branch, s *config.BranchSettings) {
				b.Name = "release/a/b"
				s.Ignore = []string{"release/*"}
			},
			wantStatus: policy.StatusStale,
		},
		{
			name: "repository file ignores the repository",
			change: func(in *policy.Input, _ *forge.Branch, _ *config.BranchSettings) {
				in.RepositoryConfig.Ignore = true
			},
			wantStatus: policy.StatusIgnored,
			wantReason: policy.ReasonRepositoryFile,
		},
		{
			name: "bookkeeper-ignore topic",
			change: func(in *policy.Input, _ *forge.Branch, _ *config.BranchSettings) {
				in.Snapshot.Repository.Topics = []string{"go", policy.IgnoreTopic}
			},
			wantStatus: policy.StatusIgnored,
			wantReason: policy.ReasonIgnoreTopic,
		},
		{
			name: "ignored is reported over ineligible",
			change: func(in *policy.Input, b *forge.Branch, _ *config.BranchSettings) {
				in.RepositoryConfig.Ignore = true
				b.Protected = true
			},
			wantStatus: policy.StatusIgnored,
			wantReason: policy.ReasonRepositoryFile,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := policy.Input{Snapshot: staleSnapshot(), Now: now}
			branch := mergedStaleBranch()
			settings := branchSettings()
			test.change(&input, &branch, &settings)

			got := policy.JudgeBranch(input, branch, settings, time.Time{})

			want := policy.Verdict{
				Status:       test.wantStatus,
				Reason:       test.wantReason,
				LastActivity: daysAgo(100),
				Tip:          "abc123",
			}
			if got != want {
				t.Errorf("JudgeBranch() = %+v, want %+v", got, want)
			}
		})
	}
}

func TestJudgeBranchStaleOnceOpenPullRequestCloses(t *testing.T) {
	input := policy.Input{Snapshot: staleSnapshot(), Now: now}
	branch := mergedStaleBranch()
	branch.HeadAuthoredAt = daysAgo(465)
	branch.OpenPullRequestHead = true

	open := policy.JudgeBranch(input, branch, branchSettings(), time.Time{})
	if open.Status != policy.StatusIneligible {
		t.Errorf("status with open pull request = %q, want %q", open.Status, policy.StatusIneligible)
	}

	branch.OpenPullRequestHead = false
	closed := policy.JudgeBranch(input, branch, branchSettings(), time.Time{})
	if closed.Status != policy.StatusStale {
		t.Errorf("status after pull request closed = %q, want %q", closed.Status, policy.StatusStale)
	}
}

func forked(visibility forge.Visibility, forks *int, action config.Action) func(*policy.Input, *config.RepositorySettings) {
	return func(in *policy.Input, s *config.RepositorySettings) {
		in.Snapshot.Repository.Visibility = visibility
		in.Snapshot.Repository.ForkCount = forks
		s.Action = action
	}
}

func TestJudgeRepositoryEligibility(t *testing.T) {
	tests := []struct {
		name       string
		change     func(*policy.Input, *config.RepositorySettings)
		wantStatus policy.Status
		wantReason policy.Reason
	}{
		{
			name:       "stale repository",
			change:     func(*policy.Input, *config.RepositorySettings) {},
			wantStatus: policy.StatusStale,
		},
		{
			name: "open pull requests block",
			change: func(in *policy.Input, _ *config.RepositorySettings) {
				in.Snapshot.OpenPullRequests = 1
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonOpenPullRequests,
		},
		{
			name: "open upstream pull request from a fork branch blocks",
			change: func(in *policy.Input, _ *config.RepositorySettings) {
				in.Snapshot.Repository.Fork = true
				in.Snapshot.Branches[0].OpenPullRequestHead = true
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonOpenPullRequests,
		},
		{
			name: "open pull requests allowed",
			change: func(in *policy.Input, s *config.RepositorySettings) {
				in.Snapshot.OpenPullRequests = 3
				in.Snapshot.Branches[0].OpenPullRequestHead = true
				s.BlockOnOpenPRs = false
			},
			wantStatus: policy.StatusStale,
		},
		{
			name: "archived repository",
			change: func(in *policy.Input, s *config.RepositorySettings) {
				in.Snapshot.Repository.Archived = true
				s.Action = config.ActionDelete
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonArchived,
		},
		{
			name: "includeArchived admits deletion",
			change: func(in *policy.Input, s *config.RepositorySettings) {
				in.Snapshot.Repository.Archived = true
				s.IncludeArchived = true
				s.Action = config.ActionDelete
			},
			wantStatus: policy.StatusStale,
		},
		{
			name: "includeArchived admits notify",
			change: func(in *policy.Input, s *config.RepositorySettings) {
				in.Snapshot.Repository.Archived = true
				s.IncludeArchived = true
				s.Action = config.ActionNotify
			},
			wantStatus: policy.StatusStale,
		},
		{
			name: "never archived again",
			change: func(in *policy.Input, s *config.RepositorySettings) {
				in.Snapshot.Repository.Archived = true
				s.IncludeArchived = true
			},
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonAlreadyArchived,
		},
		{
			name:       "private repository with forks is not deleted",
			change:     forked(forge.VisibilityPrivate, new(1), config.ActionDelete),
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonPrivateForks,
		},
		{
			name:       "internal repository with an unknown fork count is not deleted",
			change:     forked(forge.VisibilityInternal, nil, config.ActionDelete),
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonPrivateForks,
		},
		{
			name:       "repository of unknown visibility with forks is not deleted",
			change:     forked("", new(2), config.ActionDelete),
			wantStatus: policy.StatusIneligible,
			wantReason: policy.ReasonPrivateForks,
		},
		{
			name:       "private repository without forks is deleted",
			change:     forked(forge.VisibilityPrivate, new(0), config.ActionDelete),
			wantStatus: policy.StatusStale,
		},
		{
			name:       "public repository with forks is deleted",
			change:     forked(forge.VisibilityPublic, new(3), config.ActionDelete),
			wantStatus: policy.StatusStale,
		},
		{
			name:       "private repository with forks is archived",
			change:     forked(forge.VisibilityPrivate, new(1), config.ActionArchive),
			wantStatus: policy.StatusStale,
		},
		{
			name:       "private repository with an unknown fork count is announced",
			change:     forked(forge.VisibilityPrivate, nil, config.ActionNotify),
			wantStatus: policy.StatusStale,
		},
		{
			name: "repository file ignores the repository",
			change: func(in *policy.Input, _ *config.RepositorySettings) {
				in.RepositoryConfig.Ignore = true
			},
			wantStatus: policy.StatusIgnored,
			wantReason: policy.ReasonRepositoryFile,
		},
		{
			name: "bookkeeper-ignore topic",
			change: func(in *policy.Input, _ *config.RepositorySettings) {
				in.Snapshot.Repository.Topics = []string{policy.IgnoreTopic}
				in.Snapshot.OpenPullRequests = 1
			},
			wantStatus: policy.StatusIgnored,
			wantReason: policy.ReasonIgnoreTopic,
		},
		{
			name: "branch ignore patterns do not ignore the repository",
			change: func(in *policy.Input, _ *config.RepositorySettings) {
				in.RepositoryConfig.Branches.Ignore = []string{"**"}
			},
			wantStatus: policy.StatusStale,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := policy.Input{Snapshot: staleSnapshot(), Now: now}
			settings := repositorySettings()
			test.change(&input, &settings)

			got := policy.JudgeRepository(input, settings, time.Time{})

			want := policy.Verdict{Status: test.wantStatus, Reason: test.wantReason, LastActivity: daysAgo(500)}
			if got != want {
				t.Errorf("JudgeRepository() = %+v, want %+v", got, want)
			}
		})
	}
}
