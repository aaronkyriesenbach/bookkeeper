package github_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/github"
)

func inspected(t *testing.T, fake *fakeGitHub, connected *github.Forge, repository *fakeRepository) forge.Repository {
	t.Helper()
	snapshot, err := connected.Inspect(context.Background(), listed(repository))
	if err != nil {
		t.Fatalf("Inspect(): %v", err)
	}
	fake.resetCalls()
	return snapshot.Repository
}

func repositoryChanges() map[string]func(*gh.Repository) {
	return map[string]func(*gh.Repository){
		"pushed":             func(r *gh.Repository) { r.PushedAt = stamp(50) },
		"issue opened":       func(r *gh.Repository) { r.OpenIssuesCount = new(1) },
		"topic added":        func(r *gh.Repository) { r.Topics = []string{"bookkeeper-ignore"} },
		"archived":           func(r *gh.Repository) { r.Archived = new(true) },
		"made private":       func(r *gh.Repository) { r.Visibility = new("private") },
		"forked":             func(r *gh.Repository) { r.ForksCount = new(1) },
		"fork count unknown": func(r *gh.Repository) { r.ForksCount = nil },
	}
}

func repositoryActions(connected *github.Forge) map[string]func(context.Context, forge.Repository) error {
	return map[string]func(context.Context, forge.Repository) error{
		"archive": connected.ArchiveRepository,
		"delete":  connected.DeleteRepository,
	}
}

func TestInspectReportsForkCountAndAStableRevision(t *testing.T) {
	fake, repository, connected, _ := mutable(t)
	repository.repository.ForksCount = new(3)

	first := inspected(t, fake, connected, repository)
	second := inspected(t, fake, connected, repository)

	if first.ForkCount == nil || *first.ForkCount != 3 {
		t.Errorf("fork count = %v, want 3", first.ForkCount)
	}
	if first.Revision == "" || first.Revision != second.Revision {
		t.Errorf("revisions = %q and %q, want one non-empty value", first.Revision, second.Revision)
	}
	repository.repository.ForksCount = nil
	if got := inspected(t, fake, connected, repository).ForkCount; got != nil {
		t.Errorf("unknown fork count = %d, want nil", *got)
	}
}

func TestRepositoryActionsRefuseAChangedRepository(t *testing.T) {
	for change, apply := range repositoryChanges() {
		t.Run(change, func(t *testing.T) {
			fake, repository, connected, _ := mutable(t)
			evaluated := inspected(t, fake, connected, repository)
			apply(repository.repository)

			for name, act := range repositoryActions(connected) {
				if err := act(context.Background(), evaluated); !errors.Is(err, forge.ErrRepositoryChanged) {
					t.Errorf("%s error = %v, want %v", name, err, forge.ErrRepositoryChanged)
				}
			}

			expectWrites(t, fake)
		})
	}
}

func TestRevisionIsReadAtTheStartOfInspect(t *testing.T) {
	fake, repository, connected, _ := mutable(t)
	fake.intercept = func(key string, _ *http.Request) *response {
		if strings.HasPrefix(key, "GET /repos/alice/project/branches") {
			repository.repository.PushedAt = stamp(50)
		}
		return nil
	}
	evaluated := inspected(t, fake, connected, repository)
	fake.intercept = nil

	err := connected.DeleteRepository(context.Background(), evaluated)

	if !errors.Is(err, forge.ErrRepositoryChanged) {
		t.Errorf("DeleteRepository() error = %v, want %v", err, forge.ErrRepositoryChanged)
	}
	expectWrites(t, fake)
}

func TestRepositoryActionsRefuseARepositoryThatWasNotInspected(t *testing.T) {
	fake, repository, connected, _ := mutable(t)

	for name, act := range repositoryActions(connected) {
		err := act(context.Background(), listed(repository))
		if err == nil || errors.Is(err, forge.ErrRepositoryChanged) {
			t.Errorf("%s error = %v, want a refusal that is reported", name, err)
		}
	}

	expectWrites(t, fake)
}
