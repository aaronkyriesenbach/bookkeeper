package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

var (
	branchActions     = []Action{ActionDelete, ActionNotify}
	repositoryActions = []Action{ActionArchive, ActionDelete, ActionNotify}
)

func (c Config) validate() error {
	problems := []error{
		validateSchedule(c.Schedule),
		validateTimezone(c.Timezone),
		c.Forge.validate(),
		c.validateApprise(),
		validateStaleAfter("branches.staleAfter", c.Branches.StaleAfter),
		validateNotices("branches.notices", c.Branches.Notices),
		validateAction("branches.action", c.Branches.Action, branchActions),
		validateGlobs("branches.ignore", c.Branches.Ignore),
		validateStaleAfter("repositories.staleAfter", c.Repositories.StaleAfter),
		validateNotices("repositories.notices", c.Repositories.Notices),
		validateAction("repositories.action", c.Repositories.Action, repositoryActions),
	}
	if c.MaxActionsPerRun < 1 {
		problems = append(problems, errors.New("maxActionsPerRun must be at least 1"))
	}
	if c.StateFile == "" {
		problems = append(problems, errors.New("stateFile must not be empty"))
	}
	if slices.Contains(c.IgnoredActors, "") {
		problems = append(problems, errors.New("ignoredActors must not contain an empty login"))
	}
	for index, rule := range c.Rules {
		problems = append(problems, rule.validate(fmt.Sprintf("rules[%d]", index)))
	}
	return errors.Join(problems...)
}

func validateSchedule(schedule string) error {
	if schedule == "" {
		return nil
	}
	if len(strings.Fields(schedule)) != 5 || strings.Contains(schedule, "=") {
		return fmt.Errorf("schedule %q must be a five-field cron expression", schedule)
	}
	parsed, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(schedule)
	if err != nil {
		return fmt.Errorf("schedule %q: %w", schedule, err)
	}
	if parsed.Next(time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)).IsZero() {
		return fmt.Errorf("schedule %q never runs", schedule)
	}
	return nil
}

func validateTimezone(timezone string) error {
	if timezone == "" || timezone == "Local" {
		return fmt.Errorf("timezone %q must name a time zone such as UTC or Europe/Paris", timezone)
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return fmt.Errorf("timezone: %w", err)
	}
	return nil
}

func (f ForgeConfig) validate() error {
	var problems []error
	if f.Type != ForgeTypeGitHub {
		problems = append(problems, fmt.Errorf("forge.type %q must be %q", f.Type, ForgeTypeGitHub))
	}
	if len(f.Accounts) == 0 {
		problems = append(problems, errors.New("forge.accounts must not be empty"))
	}
	seen := make(map[string]bool, len(f.Accounts))
	for index, account := range f.Accounts {
		field := fmt.Sprintf("forge.accounts[%d]", index)
		login := strings.ToLower(account.Name)
		switch {
		case account.Name == "":
			problems = append(problems, fmt.Errorf("%s.name is required", field))
		case seen[login]:
			problems = append(problems, fmt.Errorf("%s.name %q is repeated", field, account.Name))
		}
		seen[login] = true
		if account.AppID <= 0 {
			problems = append(problems, fmt.Errorf("%s.appId must be a positive number", field))
		}
		if account.PrivateKeyFile == "" {
			problems = append(problems, fmt.Errorf("%s.privateKeyFile is required", field))
		}
	}
	return errors.Join(problems...)
}

func (c Config) validateApprise() error {
	if c.Apprise == nil {
		if c.DryRun {
			return nil
		}
		return errors.New("apprise is required unless dryRun is true")
	}
	return c.Apprise.validate()
}

func (a Apprise) validate() error {
	var problems []error
	parsed, err := url.Parse(a.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		problems = append(problems, errors.New("apprise.url must be an http or https URL"))
	}
	if (a.Key == "") == (len(a.URLs) == 0) {
		problems = append(problems, errors.New("apprise needs either key or urls, and not both"))
	}
	if a.Tag != "" && len(a.URLs) > 0 {
		problems = append(problems, errors.New("apprise.tag only applies to a saved configuration key"))
	}
	if slices.Contains(a.URLs, "") {
		problems = append(problems, errors.New("apprise.urls must not contain an empty entry"))
	}
	if a.MaxBodyLength < 1 {
		problems = append(problems, errors.New("apprise.maxBodyLength must be at least 1"))
	}
	return errors.Join(problems...)
}

func (r Rule) validate(field string) error {
	problems := []error{r.Match.validate(field + ".match")}
	if r.Match.Branch != "" && r.Repositories != nil {
		problems = append(problems, fmt.Errorf("%s.repositories is not allowed in a rule matching on branch", field))
	}
	if branches := r.Branches; branches != nil {
		if branches.StaleAfter != nil {
			problems = append(problems, validateStaleAfter(field+".branches.staleAfter", *branches.StaleAfter))
		}
		if branches.Notices != nil {
			problems = append(problems, validateNotices(field+".branches.notices", *branches.Notices))
		}
		if branches.Action != nil {
			problems = append(problems, validateAction(field+".branches.action", *branches.Action, branchActions))
		}
		problems = append(problems, validateGlobs(field+".branches.ignore", branches.Ignore))
	}
	if repositories := r.Repositories; repositories != nil {
		if repositories.StaleAfter != nil {
			problems = append(problems, validateStaleAfter(field+".repositories.staleAfter", *repositories.StaleAfter))
		}
		if repositories.Notices != nil {
			problems = append(problems, validateNotices(field+".repositories.notices", *repositories.Notices))
		}
	}
	return errors.Join(problems...)
}

func (m Match) validate(field string) error {
	if m.Fork == nil && m.Visibility == "" && m.Branch == "" {
		return fmt.Errorf("%s needs at least one of fork, visibility or branch", field)
	}
	switch m.Visibility {
	case "", forge.VisibilityPublic, forge.VisibilityPrivate, forge.VisibilityInternal:
	default:
		return fmt.Errorf("%s.visibility %q must be public, private or internal", field, m.Visibility)
	}
	if m.Branch != "" {
		return validateGlobs(field+".branch", []string{m.Branch})
	}
	return nil
}

func validateStaleAfter(field string, staleAfter Duration) error {
	if staleAfter <= 0 {
		return fmt.Errorf("%s must be longer than zero", field)
	}
	return nil
}

func validateNotices(field string, notices Notices) error {
	if notices.Empty() {
		return nil
	}
	if len(notices.Durations) == 0 {
		return fmt.Errorf("%s needs at least one duration", field)
	}
	if notices.Floor() <= 0 {
		return fmt.Errorf("%s durations must be longer than zero", field)
	}
	sorted := slices.Sorted(slices.Values(notices.Durations))
	if len(slices.Compact(sorted)) != len(notices.Durations) {
		return fmt.Errorf("%s has duplicate durations", field)
	}
	return nil
}

func validateAction(field string, action Action, allowed []Action) error {
	if !slices.Contains(allowed, action) {
		return fmt.Errorf("%s %q must be one of %q", field, action, allowed)
	}
	return nil
}

func validateGlobs(field string, patterns []string) error {
	for _, pattern := range patterns {
		if !validGlob(pattern) {
			return fmt.Errorf("%s has an invalid glob %q", field, pattern)
		}
	}
	return nil
}
