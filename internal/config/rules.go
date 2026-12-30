package config

import (
	"slices"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

func (c Config) BranchSettingsFor(repo forge.Repository, branch string) BranchSettings {
	settings := c.Branches
	settings.Ignore = slices.Clone(settings.Ignore)
	for _, rule := range c.Rules {
		overrides := rule.Branches
		if overrides == nil || !rule.Match.matchesRepository(repo) || !rule.Match.matchesBranch(branch) {
			continue
		}
		if overrides.StaleAfter != nil {
			settings.StaleAfter = *overrides.StaleAfter
		}
		if overrides.Notices != nil {
			settings.Notices = *overrides.Notices
		}
		if overrides.Action != nil {
			settings.Action = *overrides.Action
		}
		if overrides.IncludeUnmerged != nil {
			settings.IncludeUnmerged = *overrides.IncludeUnmerged
		}
		settings.Ignore = append(settings.Ignore, overrides.Ignore...)
	}
	settings.Notices = settings.Notices.clone()
	return settings
}

func (c Config) RepositorySettingsFor(repo forge.Repository) RepositorySettings {
	settings := c.Repositories
	for _, rule := range c.Rules {
		overrides := rule.Repositories
		if overrides == nil || rule.Match.Branch != "" || !rule.Match.matchesRepository(repo) {
			continue
		}
		if overrides.StaleAfter != nil {
			settings.StaleAfter = *overrides.StaleAfter
		}
		if overrides.Notices != nil {
			settings.Notices = *overrides.Notices
		}
	}
	settings.Notices = settings.Notices.clone()
	return settings
}

func (m Match) matchesRepository(repo forge.Repository) bool {
	if m.Fork != nil && *m.Fork != repo.Fork {
		return false
	}
	return m.Visibility == "" || m.Visibility == repo.Visibility
}

func (m Match) matchesBranch(branch string) bool {
	return m.Branch == "" || MatchGlob(m.Branch, branch)
}
