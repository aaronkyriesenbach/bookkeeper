package config_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const ruleDocument = minimalForge + `
branches:
  ignore: ["release/*"]
rules:
  - match:
      fork: true
    branches:
      staleAfter: 180d
      action: notify
      includeUnmerged: true
      ignore: ["vendor/**"]
    repositories:
      staleAfter: 30d
      notices: []
  - match:
      visibility: private
    branches:
      staleAfter: 200d
      ignore: ["private/*"]
  - match:
      fork: true
      visibility: private
      branch: "spike/**"
    branches:
      notices: [2d]
      action: delete
      includeUnmerged: false
      ignore: ["spike/keep"]
  - match:
      fork: false
    repositories:
      staleAfter: 400d
`

func TestBranchSettingsFor(t *testing.T) {
	parsed := mustParse(t, ruleDocument)
	cases := []struct {
		name   string
		repo   forge.Repository
		branch string
		want   config.BranchSettings
	}{
		{
			name:   "global only",
			repo:   forge.Repository{Visibility: forge.VisibilityPublic},
			branch: "spike/a",
			want: config.BranchSettings{
				StaleAfter: 90 * day,
				Notices:    defaultNotices(),
				Action:     config.ActionDelete,
				Ignore:     []string{"release/*"},
			},
		},
		{
			name:   "later rule overrides field by field",
			repo:   forge.Repository{Fork: true, Visibility: forge.VisibilityPrivate},
			branch: "topic",
			want: config.BranchSettings{
				StaleAfter:      200 * day,
				Notices:         defaultNotices(),
				Action:          config.ActionNotify,
				IncludeUnmerged: true,
				Ignore:          []string{"release/*", "vendor/**", "private/*"},
			},
		},
		{
			name:   "all match keys match",
			repo:   forge.Repository{Fork: true, Visibility: forge.VisibilityPrivate},
			branch: "spike/a/b",
			want: config.BranchSettings{
				StaleAfter: 200 * day,
				Notices:    config.Notices{Durations: []config.Duration{2 * day}},
				Action:     config.ActionDelete,
				Ignore:     []string{"release/*", "vendor/**", "private/*", "spike/keep"},
			},
		},
		{
			name:   "one match key differs",
			repo:   forge.Repository{Fork: true, Visibility: forge.VisibilityPublic},
			branch: "spike/a",
			want: config.BranchSettings{
				StaleAfter:      180 * day,
				Notices:         defaultNotices(),
				Action:          config.ActionNotify,
				IncludeUnmerged: true,
				Ignore:          []string{"release/*", "vendor/**"},
			},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := parsed.BranchSettingsFor(test.repo, test.branch)
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("BranchSettingsFor\n got %+v\nwant %+v", got, test.want)
			}
		})
	}
}

func TestRepositorySettingsFor(t *testing.T) {
	parsed := mustParse(t, ruleDocument)
	cases := []struct {
		name       string
		repo       forge.Repository
		staleAfter config.Duration
		notices    config.Notices
	}{
		{"fork", forge.Repository{Fork: true, Visibility: forge.VisibilityPrivate}, 30 * day, config.Notices{}},
		{"source", forge.Repository{Visibility: forge.VisibilityPublic}, 400 * day, defaultNotices()},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := parsed.RepositorySettingsFor(test.repo)
			if got.StaleAfter != test.staleAfter {
				t.Errorf("StaleAfter = %v, want %v", got.StaleAfter, test.staleAfter)
			}
			if got.Notices.Final != test.notices.Final || !slices.Equal(got.Notices.Durations, test.notices.Durations) {
				t.Errorf("Notices = %+v, want %+v", got.Notices, test.notices)
			}
			if got.Action != config.ActionArchive || !got.BlockOnOpenPRs || got.IncludeArchived {
				t.Errorf("global settings changed: %+v", got)
			}
		})
	}
}

func TestSettingsDoNotShareMemoryWithConfig(t *testing.T) {
	parsed := mustParse(t, ruleDocument)
	repo := forge.Repository{Visibility: forge.VisibilityPublic}

	branch := parsed.BranchSettingsFor(repo, "topic")
	branch.Ignore[0] = "changed"
	branch.Notices.Durations[0] = week
	repository := parsed.RepositorySettingsFor(repo)
	repository.Notices.Durations[0] = week

	if parsed.Branches.Ignore[0] != "release/*" {
		t.Errorf("Ignore was changed through the result: %v", parsed.Branches.Ignore)
	}
	if parsed.Branches.Notices.Durations[0] != 30*day || parsed.Repositories.Notices.Durations[0] != 30*day {
		t.Errorf("Notices were changed through the result")
	}
}

func TestIgnoreGlobsDoNotCrossSlash(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"release/*", "release/a", true},
		{"release/*", "release/a/b", false},
		{"release/**", "release/a/b", true},
		{"release/*", "release", false},
		{"*", "feature/a", false},
	}
	for _, test := range cases {
		if got := config.MatchGlob(test.pattern, test.name); got != test.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", test.pattern, test.name, got, test.want)
		}
	}
}
