package runner

import (
	"context"
	"fmt"
	"slices"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

func (p *pass) recoverActions(ctx context.Context) error {
	unfinished, err := p.state.UnfinishedActions()
	if err != nil {
		return err
	}
	for _, action := range unfinished {
		log := p.Log.With("repository", action.RepositoryName, "branch", action.Item.Branch,
			"action", string(action.Action), "sha", action.Tip)
		if p.Config.DryRun {
			log.Info("dry run: an earlier action has no recorded result")
			continue
		}
		result, known, err := p.outcome(ctx, action)
		if err != nil {
			return err
		}
		if !known {
			log.Warn("cannot yet tell whether an interrupted action happened")
			continue
		}
		if err := p.state.FinishAction(action, result, p.Now()); err != nil {
			return err
		}
		log.Info("resolved an interrupted action", "result", string(result))
		if result == store.ResultUnknown {
			if err := p.reportUnknownOutcome(action); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *pass) reportUnknownOutcome(action store.Action) error {
	sha := ""
	if action.Tip != "" {
		sha = " (at " + action.Tip + ")"
	}
	key := store.ProblemKey{Kind: store.ProblemUnknownOutcome, Item: action.Item}
	err := p.report(store.Problem{
		Key:            key,
		RepositoryName: action.RepositoryName,
		Message: fmt.Sprintf("an interrupted attempt to %s %s%s has an unknown outcome",
			action.Action, describe(action.Item), sha),
	})
	if err != nil {
		return err
	}
	return p.state.ClearProblem(key)
}

func (p *pass) outcome(ctx context.Context, action store.Action) (store.ActionResult, bool, error) {
	if !p.configured(action.Account) {
		return store.ResultUnknown, true, nil
	}
	listed, repository, found := p.findRepository(action.Item.Repository)
	deletesRepository := action.Item.Branch == "" && action.Action == config.ActionDelete
	switch {
	case !found && !p.allListed():
		return "", false, nil
	case !found && deletesRepository:
		return store.ResultDone, true, nil
	case !found:
		return store.ResultUnknown, true, nil
	case deletesRepository:
		return store.ResultNotDone, true, nil
	case action.Item.Branch == "":
		if repository.Archived {
			return store.ResultDone, true, nil
		}
		return store.ResultNotDone, true, nil
	}
	snapshot, ok, err := p.inspect(ctx, listed, repository, action.Item.Branch)
	if err != nil || !ok {
		return "", false, err
	}
	exists := slices.ContainsFunc(snapshot.Branches, func(branch forge.Branch) bool {
		return branch.Name == action.Item.Branch
	})
	if exists {
		return store.ResultNotDone, true, nil
	}
	return store.ResultDone, true, nil
}
