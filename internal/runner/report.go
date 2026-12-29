package runner

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/aaronkyriesenbach/bookkeeper/internal/countdown"
	"github.com/aaronkyriesenbach/bookkeeper/internal/notify"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

type outbox struct {
	digest    notify.Digest
	onDeliver map[notify.ID]func() error
}

func (o *outbox) track(onDeliver func() error) notify.ID {
	id := notify.ID(strconv.Itoa(len(o.onDeliver)))
	o.onDeliver[id] = onDeliver
	return id
}

func (p *pass) report(problem store.Problem) error {
	p.Log.Error("problem", "kind", string(problem.Key.Kind), "account", problem.Key.Account,
		"repository", problem.RepositoryName, "branch", problem.Key.Item.Branch, "message", problem.Message)
	if problem.Key.Kind != store.ProblemRepositoryFile {
		p.failed = true
	}
	p.current[problem.Key] = true
	if p.Config.DryRun {
		return nil
	}
	return p.state.RecordProblem(problem, p.now)
}

func (p *pass) clearResolvedProblems(context.Context) error {
	if p.Config.DryRun {
		return nil
	}
	problems, err := p.state.Problems()
	if err != nil {
		return err
	}
	for _, problem := range problems {
		if p.current[problem.Key] {
			continue
		}
		resolved, err := p.resolved(problem.Key)
		if err != nil {
			return err
		}
		if !resolved {
			continue
		}
		if err := p.state.ClearProblem(problem.Key); err != nil {
			return err
		}
	}
	return nil
}

func (p *pass) resolved(key store.ProblemKey) (bool, error) {
	switch key.Kind {
	case store.ProblemAccount:
		return p.listings[strings.ToLower(key.Account)] != nil || !p.configured(key.Account), nil
	case store.ProblemInspect:
		return p.readable[key.Item.Repository] || p.vanished(key.Item.Repository), nil
	case store.ProblemRepositoryFile, store.ProblemExpired:
		return p.inspected[key.Item.Repository] || p.vanished(key.Item.Repository), nil
	case store.ProblemAction:
		_, counting, err := p.state.Countdown(key.Item)
		return !counting, err
	case store.ProblemUnknownOutcome:
		return true, nil
	case store.ProblemDelivery:
		return false, nil
	}
	return false, fmt.Errorf("unknown problem kind %q", key.Kind)
}

func (p *pass) deliver(ctx context.Context) error {
	if p.Config.DryRun {
		return nil
	}
	pending, err := p.compose()
	if err != nil {
		return err
	}
	delivered, sendErr := p.Notifier.Send(ctx, pending.digest)
	for _, id := range delivered {
		if err := pending.onDeliver[id](); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("run interrupted: %w", err)
	}
	key := store.ProblemKey{Kind: store.ProblemDelivery}
	if sendErr == nil {
		return p.state.ClearProblem(key)
	}
	return p.report(store.Problem{Key: key, Message: fmt.Sprintf("a notification could not be delivered: %v", sendErr)})
}

func (p *pass) compose() (outbox, error) {
	pending := outbox{onDeliver: map[notify.ID]func() error{}}
	completed, err := p.state.UnreportedActions()
	if err != nil {
		return outbox{}, err
	}
	for _, action := range completed {
		pending.digest.Completed = append(pending.digest.Completed, notify.CompletedAction{
			ID:     pending.track(func() error { return p.state.MarkActionReported(action.ID) }),
			Item:   notify.Item{Repository: action.RepositoryName, Branch: action.Item.Branch},
			Action: action.Action,
			Tip:    action.Tip,
		})
	}
	for _, notice := range p.notices {
		pending.digest.Notices = append(pending.digest.Notices, notify.Notice{
			ID:     pending.track(p.saveDelivered(notice.item, notice.state, notice.step)),
			Item:   notify.Item{Repository: notice.repositoryName, Branch: notice.item.Branch},
			Action: notice.state.Terms.Action,
			Due:    dueOf(notice.step),
		})
	}
	for _, queued := range p.queued {
		pending.digest.Queued = append(pending.digest.Queued, notify.QueuedAction{
			ID:     pending.track(p.saveDelivered(queued.item, queued.state, queued.step)),
			Item:   notify.Item{Repository: queued.repositoryName, Branch: queued.item.Branch},
			Action: queued.state.Terms.Action,
		})
	}
	problems, err := p.state.Problems()
	if err != nil {
		return outbox{}, err
	}
	for _, problem := range problems {
		if problem.Reported {
			continue
		}
		pending.digest.Problems = append(pending.digest.Problems, notify.Problem{
			ID:         pending.track(func() error { return p.state.MarkProblemReported(problem.Key) }),
			Repository: problem.RepositoryName,
			Message:    problem.Message,
		})
	}
	return pending, nil
}

func (p *pass) saveDelivered(item store.Item, state countdown.State, step countdown.Step) func() error {
	return func() error {
		return p.state.SaveCountdown(item, countdown.Delivered(state, step, p.now))
	}
}
