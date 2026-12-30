package runner

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/countdown"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/notify"
	"github.com/aaronkyriesenbach/bookkeeper/internal/policy"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

type view struct {
	listing *listing
	input   policy.Input
}

type pendingNotice struct {
	item           store.Item
	repositoryName string
	state          countdown.State
	step           countdown.Step
}

func (v view) repository() forge.Repository {
	return v.input.Snapshot.Repository
}

func (v view) branch(name string) (forge.Branch, bool) {
	index := slices.IndexFunc(v.input.Snapshot.Branches, func(branch forge.Branch) bool { return branch.Name == name })
	if index < 0 {
		return forge.Branch{}, false
	}
	return v.input.Snapshot.Branches[index], true
}

func (p *pass) evaluateRepositories(ctx context.Context) error {
	for _, account := range p.Accounts {
		listed := p.listed(account)
		if listed == nil {
			continue
		}
		for _, repository := range listed.repositories {
			if p.inspected[repository.ID] {
				continue
			}
			if err := p.evaluateRepository(ctx, listed, repository); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *pass) evaluateRepository(ctx context.Context, listed *listing, repository forge.Repository) error {
	inspected, ok, err := p.read(ctx, listed, repository, "")
	if err != nil || !ok {
		return err
	}
	p.inspected[repository.ID] = true
	items := []store.Item{{Repository: repository.ID}}
	for _, branch := range inspected.input.Snapshot.Branches {
		items = append(items, store.Item{Repository: repository.ID, Branch: branch.Name})
	}
	for _, item := range items {
		state, step, err := p.evaluate(inspected, item)
		if err != nil {
			return err
		}
		if step.Kind == countdown.StepAct {
			if err := p.addCandidate(listed, repository, inspected, item, state); err != nil {
				return err
			}
		}
	}
	return p.forgetVanishedBranches(inspected)
}

func inspectItem(
	ctx context.Context,
	target forge.Forge,
	repository forge.Repository,
	branch string,
) (forge.Snapshot, error) {
	var snapshot forge.Snapshot
	var err error
	if branch == "" {
		snapshot, err = target.Inspect(ctx, repository)
	} else {
		snapshot, err = target.InspectBranch(ctx, repository, branch)
	}
	if err == nil && snapshot.Repository.ID != repository.ID {
		err = errors.New("the answer describes a different repository")
	}
	return snapshot, err
}

func (p *pass) inspect(
	ctx context.Context,
	listed *listing,
	repository forge.Repository,
	branch string,
) (forge.Snapshot, bool, error) {
	snapshot, err := inspectItem(ctx, listed.forge, repository, branch)
	if ctx.Err() != nil {
		return forge.Snapshot{}, false, fmt.Errorf("run interrupted: %w", ctx.Err())
	}
	if err != nil {
		return forge.Snapshot{}, false, p.report(store.Problem{
			Key:            store.ProblemKey{Kind: store.ProblemInspect, Item: store.Item{Repository: repository.ID}},
			RepositoryName: fullName(repository),
			Message:        fmt.Sprintf("could not be read, so nothing in it was judged: %v", err),
		})
	}
	p.readable[repository.ID] = true
	return snapshot, true, nil
}

func (p *pass) read(
	ctx context.Context,
	listed *listing,
	repository forge.Repository,
	branch string,
) (view, bool, error) {
	snapshot, ok, err := p.inspect(ctx, listed, repository, branch)
	if err != nil || !ok {
		return view{}, false, err
	}
	repositoryConfig, err := config.ResolveRepositoryFiles(snapshot.Files, snapshot.UpstreamFiles)
	if err != nil {
		return view{}, false, p.report(store.Problem{
			Key:            store.ProblemKey{Kind: store.ProblemRepositoryFile, Item: store.Item{Repository: repository.ID}},
			RepositoryName: fullName(repository),
			Message:        fmt.Sprintf("skipped because of an invalid repository file: %v", err),
		})
	}
	return view{
		listing: listed,
		input: policy.Input{
			Snapshot:         snapshot,
			RepositoryConfig: repositoryConfig,
			IgnoredActors:    p.Config.IgnoredActors,
			Now:              p.now,
		},
	}, true, nil
}

func (p *pass) judge(inspected view, item store.Item, firstSeen time.Time) (policy.Verdict, countdown.Terms, error) {
	repository := inspected.repository()
	capabilities := inspected.listing.forge.Capabilities()
	var verdict policy.Verdict
	var terms countdown.Terms
	if item.Branch == "" {
		settings := p.Config.RepositorySettingsFor(repository)
		verdict = policy.JudgeRepository(inspected.input, settings, firstSeen)
		terms = countdown.Terms{
			Action:     performable(settings.Action, item, capabilities),
			StaleAfter: settings.StaleAfter,
			Notices:    settings.Notices,
		}
	} else {
		branch, found := inspected.branch(item.Branch)
		if !found {
			return policy.Verdict{}, countdown.Terms{}, fmt.Errorf("branch %q is not in the snapshot", item.Branch)
		}
		settings := p.Config.BranchSettingsFor(repository, item.Branch)
		verdict = policy.JudgeBranch(inspected.input, branch, settings, firstSeen)
		terms = countdown.Terms{
			Action:     performable(settings.Action, item, capabilities),
			StaleAfter: settings.StaleAfter,
			Notices:    settings.Notices,
		}
	}
	terms.LastActivity = verdict.LastActivity
	return verdict, terms, nil
}

func performable(action config.Action, item store.Item, capabilities forge.Capabilities) config.Action {
	supported := false
	switch {
	case item.Branch != "":
		supported = action == config.ActionDelete && capabilities.DeleteBranch
	case action == config.ActionArchive:
		supported = capabilities.ArchiveRepository
	case action == config.ActionDelete:
		supported = capabilities.DeleteRepository
	}
	if !supported {
		return config.ActionNotify
	}
	return action
}

func (p *pass) evaluate(inspected view, item store.Item) (countdown.State, countdown.Step, error) {
	nothing := func(err error) (countdown.State, countdown.Step, error) {
		return countdown.State{}, countdown.Step{}, err
	}
	firstSeen, known, err := p.state.FirstSeen(item)
	if err != nil {
		return nothing(err)
	}
	if !known && !p.Config.DryRun {
		if err := p.state.RememberItem(item, p.now); err != nil {
			return nothing(err)
		}
		firstSeen = p.now
	}
	verdict, terms, err := p.judge(inspected, item, firstSeen)
	if err != nil {
		return nothing(err)
	}
	repositoryName := fullName(inspected.repository())
	p.Log.Info("verdict", "repository", repositoryName, "branch", item.Branch, "status", string(verdict.Status),
		"reason", string(verdict.Reason), "lastActivity", verdict.LastActivity)
	if verdict.Status != policy.StatusStale {
		if p.Config.DryRun || verdict.Status == policy.StatusUnstarted {
			return nothing(nil)
		}
		return nothing(p.state.DeleteCountdown(item))
	}
	stored, _, err := p.state.Countdown(item)
	if err != nil {
		return nothing(err)
	}
	state, step := countdown.Plan(stored, terms, p.now, p.Schedule)
	if err := p.saveCountdown(item, stored, state); err != nil {
		return nothing(err)
	}
	if step.Expired {
		err := p.report(store.Problem{
			Key:            store.ProblemKey{Kind: store.ProblemExpired, Item: item},
			RepositoryName: repositoryName,
			Message:        "the quoted time for " + describe(item) + " passed without the action; it is announced again",
		})
		if err != nil {
			return nothing(err)
		}
	}
	if step.Kind == countdown.StepNotice {
		p.notices = append(p.notices, pendingNotice{item: item, repositoryName: repositoryName, state: state, step: step})
		p.logStep("notice due", repositoryName, item, state, step)
	}
	return state, step, nil
}

func (p *pass) saveCountdown(item store.Item, stored, state countdown.State) error {
	if p.Config.DryRun || reflect.DeepEqual(stored, state) {
		return nil
	}
	return p.state.SaveCountdown(item, state)
}

func (p *pass) logStep(message, repositoryName string, item store.Item, state countdown.State, step countdown.Step) {
	p.Log.Info(message, "repository", repositoryName, "branch", item.Branch, "action", string(state.Terms.Action),
		"due", step.Due, "dryRun", p.Config.DryRun)
}

func describe(item store.Item) string {
	if item.Branch == "" {
		return "the repository"
	}
	return "branch " + item.Branch
}

func dueOf(step countdown.Step) notify.Due {
	switch {
	case step.NextRun:
		return notify.Due{Kind: notify.DueNextRun, At: step.Due}
	case step.Exact:
		return notify.Due{Kind: notify.DueExact, At: step.Due}
	}
	return notify.Due{Kind: notify.DueOnOrAfter, At: step.Due}
}

func (p *pass) forgetVanishedBranches(inspected view) error {
	if p.Config.DryRun {
		return nil
	}
	items, err := p.state.Items()
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.Repository != inspected.repository().ID || item.Branch == "" {
			continue
		}
		if _, found := inspected.branch(item.Branch); found {
			continue
		}
		if err := p.state.ForgetItem(item); err != nil {
			return err
		}
	}
	return nil
}

func (p *pass) forgetVanishedRepositories(context.Context) error {
	if p.Config.DryRun || !p.allListed() {
		return nil
	}
	items, err := p.state.Items()
	if err != nil {
		return err
	}
	for _, item := range items {
		if !p.vanished(item.Repository) {
			continue
		}
		if err := p.state.ForgetItem(item); err != nil {
			return err
		}
	}
	return nil
}
