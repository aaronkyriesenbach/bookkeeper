package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/countdown"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

const actionTimeout = 2 * time.Minute

type candidate struct {
	listing      *listing
	repository   forge.Repository
	item         store.Item
	state        countdown.State
	failedBefore bool
	tip          string
}

type pendingQueued struct {
	item           store.Item
	repositoryName string
	state          countdown.State
	step           countdown.Step
}

func (p *pass) listed(account Account) *listing {
	return p.listings[strings.ToLower(account.Name)]
}

func (p *pass) addCandidate(
	listed *listing,
	repository forge.Repository,
	inspected view,
	item store.Item,
	state countdown.State,
) error {
	last, attempted, err := p.state.LastActionResult(item)
	if err != nil {
		return err
	}
	branch, _ := inspected.branch(item.Branch)
	p.candidates = append(p.candidates, candidate{
		listing:      listed,
		repository:   repository,
		item:         item,
		state:        state,
		failedBefore: attempted && last != store.ResultDone,
		tip:          branch.Tip,
	})
	return nil
}

func compareCandidates(a, b candidate) int {
	return cmp.Or(
		compareBools(a.failedBefore, b.failedBefore),
		a.state.Due.Compare(b.state.Due),
		compareBools(a.item.Branch == "", b.item.Branch == ""),
		strings.Compare(fullName(a.repository), fullName(b.repository)),
		strings.Compare(a.item.Branch, b.item.Branch),
	)
}

func compareBools(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func (p *pass) act(ctx context.Context) error {
	slices.SortFunc(p.candidates, compareCandidates)
	attempts := 0
	deleted := map[forge.RepositoryID]bool{}
	for _, next := range p.candidates {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("run interrupted: %w", err)
		}
		if deleted[next.item.Repository] {
			continue
		}
		if attempts >= p.Config.MaxActionsPerRun {
			if err := p.hold(next); err != nil {
				return err
			}
			continue
		}
		if p.Config.DryRun {
			attempts++
			p.Log.Info("dry run: would act", "repository", fullName(next.repository), "branch", next.item.Branch,
				"action", string(next.state.Terms.Action), "sha", next.tip)
			continue
		}
		unresolved, err := p.unresolved(next.item)
		if err != nil {
			return err
		}
		if unresolved {
			p.Log.Warn("not acting while an earlier action has no known outcome",
				"repository", fullName(next.repository), "branch", next.item.Branch)
			continue
		}
		latest, ok, err := p.read(ctx, next.listing, next.repository, next.item.Branch)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		attempted, succeeded, err := p.recheckAndPerform(ctx, latest, next)
		if err != nil {
			return err
		}
		if !attempted {
			continue
		}
		attempts++
		if succeeded && next.item.Branch == "" && next.state.Terms.Action == config.ActionDelete {
			deleted[next.item.Repository] = true
		}
	}
	return nil
}

func (p *pass) recheckAndPerform(ctx context.Context, latest view, next candidate) (attempted, succeeded bool, err error) {
	item := next.item
	branch, found := latest.branch(item.Branch)
	if item.Branch != "" && !found {
		return false, false, p.state.ForgetItem(item)
	}
	state, step, err := p.evaluate(latest, item)
	if err != nil || step.Kind != countdown.StepAct {
		return false, false, err
	}
	if item.Branch != "" && branch.Tip != next.tip {
		p.Log.Info("not acting: the branch moved during this run", "repository", fullName(latest.repository()),
			"branch", item.Branch, "evaluated", next.tip, "sha", branch.Tip)
		return false, false, nil
	}
	succeeded, err = p.perform(ctx, latest, item, branch, state.Terms.Action)
	return true, succeeded, err
}

func (p *pass) perform(
	ctx context.Context,
	latest view,
	item store.Item,
	branch forge.Branch,
	action config.Action,
) (bool, error) {
	repository := latest.repository()
	record := store.Action{
		Account:        latest.listing.account,
		Item:           item,
		RepositoryName: fullName(repository),
		Action:         action,
		Tip:            branch.Tip,
		Started:        p.Now(),
	}
	var err error
	if record.ID, err = p.state.StartAction(record); err != nil {
		return false, err
	}
	log := p.Log.With("repository", record.RepositoryName, "branch", item.Branch, "action", string(action), "sha", record.Tip)
	log.Info("attempting action")

	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionTimeout)
	defer cancel()
	failure := mutate(bounded, latest.listing.forge, repository, branch, item, action)

	result := store.ResultDone
	switch {
	case errors.Is(failure, forge.ErrTipMoved):
		result = store.ResultTipMoved
		log.Info("not done: the branch moved since it was evaluated")
	case errors.Is(failure, forge.ErrRepositoryChanged):
		result = store.ResultNotDone
		log.Info("not done: the repository changed since it was evaluated")
	case failure != nil:
		done, checkFailure := happened(ctx, latest.listing.forge, repository, item, action)
		switch {
		case checkFailure != nil:
			unknown := fmt.Errorf("%w; whether it happened is not yet known: %w", failure, checkFailure)
			return false, p.reportFailedAction(record, unknown)
		case done:
			log.Warn("action completed although the forge answered with an error", "error", failure.Error())
		default:
			result = store.ResultFailed
		}
	default:
		log.Info("action completed")
	}
	if err := p.state.FinishAction(record, result, p.Now()); err != nil {
		return false, err
	}
	if result != store.ResultFailed {
		return result == store.ResultDone, nil
	}
	return false, p.reportFailedAction(record, failure)
}

func (p *pass) reportFailedAction(record store.Action, failure error) error {
	sha := ""
	if record.Tip != "" {
		sha = " (at " + record.Tip + ")"
	}
	return p.report(store.Problem{
		Key:            store.ProblemKey{Kind: store.ProblemAction, Item: record.Item},
		RepositoryName: record.RepositoryName,
		Message:        fmt.Sprintf("could not %s %s%s: %v", record.Action, describe(record.Item), sha, failure),
	})
}

func happened(
	ctx context.Context,
	target forge.Forge,
	repository forge.Repository,
	item store.Item,
	action config.Action,
) (bool, error) {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionTimeout)
	defer cancel()
	if item.Branch != "" {
		snapshot, err := inspectItem(bounded, target, repository, item.Branch)
		if err != nil {
			return false, err
		}
		return !slices.ContainsFunc(snapshot.Branches, func(branch forge.Branch) bool { return branch.Name == item.Branch }), nil
	}
	repositories, err := target.Repositories(bounded)
	if err != nil {
		return false, err
	}
	index := slices.IndexFunc(repositories, func(listed forge.Repository) bool { return listed.ID == repository.ID })
	switch {
	case index >= 0:
		return action == config.ActionArchive && repositories[index].Archived, nil
	case action == config.ActionDelete:
		return true, nil
	}
	return false, errors.New("the repository is no longer listed")
}

func mutate(
	ctx context.Context,
	target forge.Forge,
	repository forge.Repository,
	branch forge.Branch,
	item store.Item,
	action config.Action,
) error {
	switch {
	case item.Branch != "" && action == config.ActionDelete && branch.Name == item.Branch && branch.Tip != "":
		return target.DeleteBranch(ctx, repository, branch)
	case item.Branch == "" && action == config.ActionArchive:
		return target.ArchiveRepository(ctx, repository)
	case item.Branch == "" && action == config.ActionDelete:
		return target.DeleteRepository(ctx, repository)
	}
	return fmt.Errorf("refusing to %s %s", action, describe(item))
}

func (p *pass) hold(next candidate) error {
	state, step := countdown.Held(next.state, p.now, p.Schedule)
	name := fullName(next.repository)
	if p.Config.DryRun {
		p.Log.Info("dry run: would be queued", "repository", name, "branch", next.item.Branch)
		return nil
	}
	if err := p.saveCountdown(next.item, next.state, state); err != nil {
		return err
	}
	p.Log.Info("held back by maxActionsPerRun", "repository", name, "branch", next.item.Branch)
	if step.Kind == countdown.StepQueued {
		p.queued = append(p.queued, pendingQueued{item: next.item, repositoryName: name, state: state, step: step})
	}
	return nil
}

func (p *pass) unresolved(item store.Item) (bool, error) {
	unfinished, err := p.state.UnfinishedActions()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(unfinished, func(action store.Action) bool { return action.Item == item }), nil
}
