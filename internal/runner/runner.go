package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/notify"
	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

type Account struct {
	Name    string
	Connect func(ctx context.Context) (forge.Forge, error)
}

type Notifier interface {
	Send(ctx context.Context, digest notify.Digest) ([]notify.ID, error)
}

type Runner struct {
	Config   config.Config
	Schedule *schedule.Schedule
	Accounts []Account
	Notifier Notifier
	Now      func() time.Time
	Log      *slog.Logger
}

type Result struct {
	Failed bool
}

type listing struct {
	account      string
	forge        forge.Forge
	repositories []forge.Repository
}

type pass struct {
	Runner
	state      *store.Store
	now        time.Time
	listings   map[string]*listing
	readable   map[forge.RepositoryID]bool
	inspected  map[forge.RepositoryID]bool
	current    map[store.ProblemKey]bool
	failed     bool
	notices    []pendingNotice
	queued     []pendingQueued
	candidates []candidate
}

func (r Runner) Run(ctx context.Context) (result Result, err error) {
	if !r.Config.DryRun && r.Notifier == nil {
		return Result{Failed: true}, errors.New("a live run needs a notifier")
	}
	open := store.Open
	if r.Config.DryRun {
		open = store.OpenReadOnly
	}
	state, err := open(r.Config.StateFile)
	if err != nil {
		return Result{Failed: true}, err
	}
	p := &pass{
		Runner:    r,
		state:     state,
		now:       r.Schedule.RunTime(r.Now()),
		listings:  map[string]*listing{},
		readable:  map[forge.RepositoryID]bool{},
		inspected: map[forge.RepositoryID]bool{},
		current:   map[store.ProblemKey]bool{},
	}
	defer func() {
		err = errors.Join(err, state.Close())
		result.Failed = p.failed || err != nil
	}()
	p.Log.Info("run started", "runTime", p.now, "dryRun", r.Config.DryRun)
	err = p.run(ctx)
	p.Log.Info("run finished", "problems", p.failed, "completed", err == nil)
	return Result{}, err
}

func (p *pass) run(ctx context.Context) error {
	steps := []func(context.Context) error{
		p.recordSchedule,
		p.listAccounts,
		p.recoverActions,
		p.evaluateRepositories,
		p.forgetVanishedRepositories,
		p.act,
		p.clearResolvedProblems,
		p.deliver,
	}
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("run interrupted: %w", err)
		}
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (p *pass) recordSchedule(context.Context) error {
	if p.Config.DryRun {
		return nil
	}
	declared := ""
	if p.Config.Schedule != "" {
		declared = p.Config.Schedule + " " + p.Config.Timezone
	}
	previous, err := p.state.Schedule()
	if err != nil || previous == declared {
		return err
	}
	p.Log.Info("schedule changed; due times only move later", "previous", previous, "current", declared)
	return p.state.SetSchedule(declared)
}

func (p *pass) listAccounts(ctx context.Context) error {
	for _, account := range p.Accounts {
		connected, repositories, err := list(ctx, account)
		if ctx.Err() != nil {
			return fmt.Errorf("run interrupted: %w", ctx.Err())
		}
		if err != nil {
			problem := store.Problem{
				Key:     store.ProblemKey{Kind: store.ProblemAccount, Account: strings.ToLower(account.Name)},
				Message: fmt.Sprintf("account %s could not be read: %v", account.Name, err),
			}
			if err := p.report(problem); err != nil {
				return err
			}
			continue
		}
		p.listings[strings.ToLower(account.Name)] = &listing{account: account.Name, forge: connected, repositories: repositories}
		p.Log.Info("account listed", "account", account.Name, "repositories", len(repositories))
	}
	return nil
}

func list(ctx context.Context, account Account) (forge.Forge, []forge.Repository, error) {
	connected, err := account.Connect(ctx)
	if err != nil {
		return nil, nil, err
	}
	repositories, err := connected.Repositories(ctx)
	if err != nil {
		return nil, nil, err
	}
	return connected, repositories, nil
}

func (p *pass) allListed() bool {
	for _, account := range p.Accounts {
		if p.listings[strings.ToLower(account.Name)] == nil {
			return false
		}
	}
	return true
}

func (p *pass) configured(account string) bool {
	for _, candidate := range p.Accounts {
		if strings.EqualFold(candidate.Name, account) {
			return true
		}
	}
	return false
}

func (p *pass) findRepository(id forge.RepositoryID) (*listing, forge.Repository, bool) {
	for _, account := range p.Accounts {
		listed := p.listings[strings.ToLower(account.Name)]
		if listed == nil {
			continue
		}
		for _, repository := range listed.repositories {
			if repository.ID == id {
				return listed, repository, true
			}
		}
	}
	return nil, forge.Repository{}, false
}

func (p *pass) vanished(id forge.RepositoryID) bool {
	_, _, found := p.findRepository(id)
	return !found && p.allListed()
}

func fullName(repository forge.Repository) string {
	return repository.Owner + "/" + repository.Name
}
