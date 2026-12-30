package forge

import (
	"context"
	"errors"
)

var (
	ErrTipMoved          = errors.New("branch tip moved since it was evaluated")
	ErrRepositoryChanged = errors.New("repository changed since it was evaluated")
)

type Forge interface {
	Capabilities() Capabilities
	Repositories(ctx context.Context) ([]Repository, error)
	Inspect(ctx context.Context, repo Repository) (Snapshot, error)
	InspectBranch(ctx context.Context, repo Repository, name string) (Snapshot, error)
	DeleteBranch(ctx context.Context, repo Repository, branch Branch) error
	ArchiveRepository(ctx context.Context, repo Repository) error
	DeleteRepository(ctx context.Context, repo Repository) error
}
