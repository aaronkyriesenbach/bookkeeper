package fake_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/fake"
)

var everything = forge.Capabilities{DeleteBranch: true, ArchiveRepository: true, DeleteRepository: true}

func snapshot(id forge.RepositoryID) forge.Snapshot {
	return forge.Snapshot{
		Repository: forge.Repository{ID: id, Name: string(id), Topics: []string{"go"}, Creator: &forge.Actor{Login: "alice"}},
		Branches: []forge.Branch{
			{Name: "main", Tip: "aaa", Default: true},
			{Name: "topic", Tip: "bbb", Pushes: []forge.Event{{Actor: forge.Actor{Login: "alice"}}}},
		},
		DeletedBranchEvents: []forge.Event{{Actor: forge.Actor{Login: "alice"}}},
		Files:               []forge.RepositoryFile{{Name: forge.RepositoryFileName, Content: []byte("ignore: false")}},
	}
}

func inspect(t *testing.T, f *fake.Forge, id forge.RepositoryID) forge.Snapshot {
	t.Helper()
	got, err := f.Inspect(context.Background(), forge.Repository{ID: id})
	if err != nil {
		t.Fatalf("Inspect(%q): %v", id, err)
	}
	return got
}

func branchNames(s forge.Snapshot) []string {
	var names []string
	for _, branch := range s.Branches {
		names = append(names, branch.Name)
	}
	return names
}

func repositoryIDs(t *testing.T, f *fake.Forge) []forge.RepositoryID {
	t.Helper()
	repositories, err := f.Repositories(context.Background())
	if err != nil {
		t.Fatalf("Repositories(): %v", err)
	}
	var ids []forge.RepositoryID
	for _, repository := range repositories {
		ids = append(ids, repository.ID)
	}
	return ids
}

func TestForgeReportsCapabilities(t *testing.T) {
	want := forge.Capabilities{DeleteBranch: true}
	if got := fake.New(want).Capabilities(); got != want {
		t.Errorf("Capabilities() = %+v, want %+v", got, want)
	}
}

func TestForgeReads(t *testing.T) {
	f := fake.New(everything, snapshot("one"), snapshot("two"))

	if got, want := repositoryIDs(t, f), []forge.RepositoryID{"one", "two"}; !slices.Equal(got, want) {
		t.Errorf("repositories = %v, want %v", got, want)
	}
	if got, want := inspect(t, f, "two"), snapshot("two"); !reflect.DeepEqual(got, want) {
		t.Errorf("Inspect() = %+v, want %+v", got, want)
	}
	if _, err := f.Inspect(context.Background(), forge.Repository{ID: "three"}); !errors.Is(err, fake.ErrNotFound) {
		t.Errorf("Inspect(unknown) error = %v, want %v", err, fake.ErrNotFound)
	}
}

func TestForgeSnapshotsAreCopies(t *testing.T) {
	seed := snapshot("one")
	f := fake.New(everything, seed)

	for _, s := range []forge.Snapshot{seed, inspect(t, f, "one")} {
		s.Repository.Topics[0] = "changed"
		s.Repository.Creator.Login = "changed"
		s.Branches[1].Tip = "changed"
		s.Branches[1].Pushes[0].Actor.Login = "changed"
		s.DeletedBranchEvents[0].Actor.Login = "changed"
		s.Files[0].Content[0] = 'X'
	}
	repositories, err := f.Repositories(context.Background())
	if err != nil {
		t.Fatalf("Repositories(): %v", err)
	}
	repositories[0].Topics[0] = "changed"

	if got, want := inspect(t, f, "one"), snapshot("one"); !reflect.DeepEqual(got, want) {
		t.Errorf("Inspect() = %+v, want %+v", got, want)
	}
}

func TestForgeInspectBranchReturnsOnlyThatBranch(t *testing.T) {
	f := fake.New(everything, snapshot("one"))
	var calls []fake.Call
	f.Intercept = func(call fake.Call) error {
		calls = append(calls, call)
		return nil
	}
	seed := snapshot("one")
	want := forge.Snapshot{Repository: seed.Repository, Branches: seed.Branches[1:2], Files: seed.Files}

	got, err := f.InspectBranch(context.Background(), forge.Repository{ID: "one"}, "topic")
	if err != nil {
		t.Fatalf("InspectBranch(): %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("InspectBranch() = %+v, want %+v", got, want)
	}
	missing, err := f.InspectBranch(context.Background(), forge.Repository{ID: "one"}, "gone")
	if err != nil || len(missing.Branches) != 0 || missing.Repository.ID != "one" {
		t.Errorf("InspectBranch(gone) = %+v, %v; want no branches", missing, err)
	}
	if _, err := f.InspectBranch(context.Background(), forge.Repository{ID: "two"}, "topic"); !errors.Is(err, fake.ErrNotFound) {
		t.Errorf("InspectBranch(unknown) error = %v, want %v", err, fake.ErrNotFound)
	}
	wantCall := fake.Call{Method: fake.MethodInspectBranch, Repository: "one", Branch: "topic"}
	if len(calls) != 3 || calls[0] != wantCall {
		t.Errorf("calls = %+v, want first %+v", calls, wantCall)
	}
}

func TestForgeSetSnapshotReplacesAndAdds(t *testing.T) {
	f := fake.New(everything, snapshot("one"))
	changed := snapshot("one")
	changed.OpenPullRequests = 4

	f.SetSnapshot(changed)
	f.SetSnapshot(snapshot("two"))

	if got := inspect(t, f, "one").OpenPullRequests; got != 4 {
		t.Errorf("open pull requests = %d, want 4", got)
	}
	if got, want := repositoryIDs(t, f), []forge.RepositoryID{"one", "two"}; !slices.Equal(got, want) {
		t.Errorf("repositories = %v, want %v", got, want)
	}
}

func TestForgeDeleteBranch(t *testing.T) {
	f := fake.New(everything, snapshot("one"))
	repository := forge.Repository{ID: "one"}

	if err := f.DeleteBranch(context.Background(), repository, forge.Branch{Name: "topic", Tip: "bbb"}); err != nil {
		t.Fatalf("DeleteBranch(): %v", err)
	}

	if got, want := branchNames(inspect(t, f, "one")), []string{"main"}; !slices.Equal(got, want) {
		t.Errorf("branches = %v, want %v", got, want)
	}
	want := []fake.Call{{Method: fake.MethodDeleteBranch, Repository: "one", Branch: "topic", Tip: "bbb"}}
	if got := f.Mutations(); !slices.Equal(got, want) {
		t.Errorf("Mutations() = %+v, want %+v", got, want)
	}
	err := f.DeleteBranch(context.Background(), repository, forge.Branch{Name: "topic", Tip: "bbb"})
	if !errors.Is(err, fake.ErrNotFound) {
		t.Errorf("second DeleteBranch() error = %v, want %v", err, fake.ErrNotFound)
	}
}

func TestForgeDeleteBranchRefusesMovedTip(t *testing.T) {
	f := fake.New(everything, snapshot("one"))
	if err := f.MoveTip("one", "topic", "ccc"); err != nil {
		t.Fatalf("MoveTip(): %v", err)
	}

	err := f.DeleteBranch(context.Background(), forge.Repository{ID: "one"}, forge.Branch{Name: "topic", Tip: "bbb"})

	if !errors.Is(err, forge.ErrTipMoved) {
		t.Errorf("DeleteBranch() error = %v, want %v", err, forge.ErrTipMoved)
	}
	if got := inspect(t, f, "one").Branches[1].Tip; got != "ccc" {
		t.Errorf("tip = %q, want %q", got, "ccc")
	}
	if got := f.Mutations(); len(got) != 0 {
		t.Errorf("Mutations() = %+v, want none", got)
	}
	if err := f.MoveTip("one", "missing", "ccc"); !errors.Is(err, fake.ErrNotFound) {
		t.Errorf("MoveTip(missing) error = %v, want %v", err, fake.ErrNotFound)
	}
}

func TestForgeArchiveAndDeleteRepository(t *testing.T) {
	f := fake.New(everything, snapshot("one"), snapshot("two"))

	if err := f.ArchiveRepository(context.Background(), forge.Repository{ID: "one"}); err != nil {
		t.Fatalf("ArchiveRepository(): %v", err)
	}
	if !inspect(t, f, "one").Repository.Archived {
		t.Error("repository one is not archived")
	}
	if err := f.DeleteRepository(context.Background(), forge.Repository{ID: "two"}); err != nil {
		t.Fatalf("DeleteRepository(): %v", err)
	}

	if got, want := repositoryIDs(t, f), []forge.RepositoryID{"one"}; !slices.Equal(got, want) {
		t.Errorf("repositories = %v, want %v", got, want)
	}
	want := []fake.Call{
		{Method: fake.MethodArchiveRepository, Repository: "one"},
		{Method: fake.MethodDeleteRepository, Repository: "two"},
	}
	if got := f.Mutations(); !slices.Equal(got, want) {
		t.Errorf("Mutations() = %+v, want %+v", got, want)
	}
}

func TestForgeRefusesAChangedRepository(t *testing.T) {
	seed := snapshot("one")
	seed.Repository.Revision = "second"
	f := fake.New(everything, seed)
	stale := forge.Repository{ID: "one", Revision: "first"}

	failures := []error{
		f.ArchiveRepository(context.Background(), stale),
		f.DeleteRepository(context.Background(), stale),
	}

	for _, err := range failures {
		if !errors.Is(err, forge.ErrRepositoryChanged) {
			t.Errorf("error = %v, want %v", err, forge.ErrRepositoryChanged)
		}
	}
	if got := f.Mutations(); len(got) != 0 {
		t.Errorf("Mutations() = %+v, want none", got)
	}
}

func TestForgeRefusesUnsupportedMutations(t *testing.T) {
	f := fake.New(forge.Capabilities{}, snapshot("one"))
	repository := forge.Repository{ID: "one"}

	failures := []error{
		f.DeleteBranch(context.Background(), repository, forge.Branch{Name: "topic", Tip: "bbb"}),
		f.ArchiveRepository(context.Background(), repository),
		f.DeleteRepository(context.Background(), repository),
	}

	for _, err := range failures {
		if !errors.Is(err, fake.ErrUnsupported) {
			t.Errorf("error = %v, want %v", err, fake.ErrUnsupported)
		}
	}
	if got := f.Mutations(); len(got) != 0 {
		t.Errorf("Mutations() = %+v, want none", got)
	}
}

func TestForgeInterceptInjectsErrorsPerCall(t *testing.T) {
	injected := errors.New("injected")
	f := fake.New(everything, snapshot("one"))
	var calls []fake.Call
	f.Intercept = func(call fake.Call) error {
		calls = append(calls, call)
		return injected
	}
	repository := forge.Repository{ID: "one"}
	ctx := context.Background()

	_, listErr := f.Repositories(ctx)
	_, inspectErr := f.Inspect(ctx, repository)
	failures := []error{
		listErr,
		inspectErr,
		f.DeleteBranch(ctx, repository, forge.Branch{Name: "topic", Tip: "bbb"}),
		f.ArchiveRepository(ctx, repository),
		f.DeleteRepository(ctx, repository),
	}

	for _, err := range failures {
		if !errors.Is(err, injected) {
			t.Errorf("error = %v, want %v", err, injected)
		}
	}
	want := []fake.Call{
		{Method: fake.MethodRepositories},
		{Method: fake.MethodInspect, Repository: "one"},
		{Method: fake.MethodDeleteBranch, Repository: "one", Branch: "topic", Tip: "bbb"},
		{Method: fake.MethodArchiveRepository, Repository: "one"},
		{Method: fake.MethodDeleteRepository, Repository: "one"},
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %+v, want %+v", calls, want)
	}
	if got := f.Mutations(); len(got) != 0 {
		t.Errorf("Mutations() = %+v, want none", got)
	}
}

func TestForgeTipCanMoveDuringADelete(t *testing.T) {
	f := fake.New(everything, snapshot("one"))
	f.Intercept = func(call fake.Call) error {
		if call.Method == fake.MethodDeleteBranch {
			return f.MoveTip(call.Repository, call.Branch, "ccc")
		}
		return nil
	}

	err := f.DeleteBranch(context.Background(), forge.Repository{ID: "one"}, forge.Branch{Name: "topic", Tip: "bbb"})

	if !errors.Is(err, forge.ErrTipMoved) {
		t.Errorf("DeleteBranch() error = %v, want %v", err, forge.ErrTipMoved)
	}
}
