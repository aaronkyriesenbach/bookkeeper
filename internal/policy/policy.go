package policy

import (
	"slices"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const IgnoreTopic = "bookkeeper-ignore"

type Status string

const (
	StatusIgnored    Status = "ignored"
	StatusIneligible Status = "ineligible"
	StatusActive     Status = "active"
	StatusUnstarted  Status = "unstarted"
	StatusStale      Status = "stale"
)

type Reason string

const (
	ReasonRepositoryFile      Reason = "repository file sets ignore"
	ReasonIgnoreTopic         Reason = "repository has the " + IgnoreTopic + " topic"
	ReasonIgnorePattern       Reason = "branch matches an ignore pattern"
	ReasonArchived            Reason = "repository is archived"
	ReasonAlreadyArchived     Reason = "repository is already archived"
	ReasonPrivateForks        Reason = "not public and may have forks, which deleting it would delete too"
	ReasonDefaultBranch       Reason = "default branch"
	ReasonProtectedBranch     Reason = "protected branch"
	ReasonOpenPullRequestHead Reason = "head of an open pull request"
	ReasonOpenPullRequestBase Reason = "base of an open pull request"
	ReasonOpenPullRequests    Reason = "repository has open pull requests"
	ReasonUnmerged            Reason = "not merged into the default branch"
)

type Input struct {
	Snapshot         forge.Snapshot
	RepositoryConfig config.RepositoryConfig
	IgnoredActors    []string
	Now              time.Time
}

type Verdict struct {
	Status       Status
	Reason       Reason
	LastActivity time.Time
	Tip          string
}

func JudgeBranch(input Input, branch forge.Branch, settings config.BranchSettings, firstSeen time.Time) Verdict {
	verdict := judge(
		input.branchIgnoreReason(branch, settings),
		input.branchIneligibleReason(branch, settings),
		input.clockStart(input.branchActivity(branch), firstSeen),
		settings.StaleAfter,
		input.Now,
	)
	verdict.Tip = branch.Tip
	return verdict
}

func JudgeRepository(input Input, settings config.RepositorySettings, firstSeen time.Time) Verdict {
	return judge(
		input.repositoryIgnoreReason(),
		input.repositoryIneligibleReason(settings),
		input.clockStart(input.repositoryActivity(), firstSeen),
		settings.StaleAfter,
		input.Now,
	)
}

func judge(ignored, ineligible Reason, lastActivity time.Time, staleAfter config.Duration, now time.Time) Verdict {
	verdict := Verdict{LastActivity: lastActivity}
	switch {
	case ignored != "":
		verdict.Status, verdict.Reason = StatusIgnored, ignored
	case ineligible != "":
		verdict.Status, verdict.Reason = StatusIneligible, ineligible
	case lastActivity.IsZero():
		verdict.Status = StatusUnstarted
	case now.Sub(lastActivity) >= time.Duration(staleAfter):
		verdict.Status = StatusStale
	default:
		verdict.Status = StatusActive
	}
	return verdict
}

func (input Input) repositoryIgnoreReason() Reason {
	switch {
	case input.RepositoryConfig.Ignore:
		return ReasonRepositoryFile
	case slices.Contains(input.Snapshot.Repository.Topics, IgnoreTopic):
		return ReasonIgnoreTopic
	}
	return ""
}

func (input Input) branchIgnoreReason(branch forge.Branch, settings config.BranchSettings) Reason {
	if reason := input.repositoryIgnoreReason(); reason != "" {
		return reason
	}
	matches := func(pattern string) bool { return config.MatchGlob(pattern, branch.Name) }
	if slices.ContainsFunc(settings.Ignore, matches) ||
		slices.ContainsFunc(input.RepositoryConfig.Branches.Ignore, matches) {
		return ReasonIgnorePattern
	}
	return ""
}

func (input Input) branchIneligibleReason(branch forge.Branch, settings config.BranchSettings) Reason {
	repository := input.Snapshot.Repository
	switch {
	case repository.Archived:
		return ReasonArchived
	case branch.Default || branch.Name == repository.DefaultBranch:
		return ReasonDefaultBranch
	case branch.Protected:
		return ReasonProtectedBranch
	case branch.OpenPullRequestHead:
		return ReasonOpenPullRequestHead
	case branch.OpenPullRequestBase:
		return ReasonOpenPullRequestBase
	case !settings.IncludeUnmerged && !merged(repository, branch.Merged):
		return ReasonUnmerged
	}
	return ""
}

func merged(repository forge.Repository, status forge.MergeStatus) bool {
	return status.ContainedInDefault ||
		status.HeadOfPullRequestMergedIntoDefault ||
		repository.Fork && status.HeadOfPullRequestMergedIntoUpstreamDefault
}

func (input Input) repositoryIneligibleReason(settings config.RepositorySettings) Reason {
	if input.Snapshot.Repository.Archived {
		if !settings.IncludeArchived {
			return ReasonArchived
		}
		if settings.Action == config.ActionArchive {
			return ReasonAlreadyArchived
		}
	}
	if settings.BlockOnOpenPRs && input.hasOpenPullRequests() {
		return ReasonOpenPullRequests
	}
	if settings.Action == config.ActionDelete && deletionReachesForks(input.Snapshot.Repository) {
		return ReasonPrivateForks
	}
	return ""
}

func deletionReachesForks(repository forge.Repository) bool {
	return repository.Visibility != forge.VisibilityPublic && (repository.ForkCount == nil || *repository.ForkCount > 0)
}

func (input Input) hasOpenPullRequests() bool {
	return input.Snapshot.OpenPullRequests > 0 ||
		slices.ContainsFunc(input.Snapshot.Branches, func(branch forge.Branch) bool {
			return branch.OpenPullRequestHead || branch.OpenPullRequestBase
		})
}
