package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

var (
	ErrNotFound    = errors.New("not found")
	ErrUnsupported = errors.New("capability not supported")
)

type Method string

const (
	MethodRepositories      Method = "Repositories"
	MethodInspect           Method = "Inspect"
	MethodInspectBranch     Method = "InspectBranch"
	MethodDeleteBranch      Method = "DeleteBranch"
	MethodArchiveRepository Method = "ArchiveRepository"
	MethodDeleteRepository  Method = "DeleteRepository"
)

type Call struct {
	Method     Method
	Repository forge.RepositoryID
	Branch     string
	Tip        string
}

type Forge struct {
	Intercept func(Call) error

	capabilities forge.Capabilities
	snapshots    []forge.Snapshot
	mutations    []Call
}

var _ forge.Forge = (*Forge)(nil)

func New(capabilities forge.Capabilities, snapshots ...forge.Snapshot) *Forge {
	f := &Forge{capabilities: capabilities}
	for _, snapshot := range snapshots {
		f.SetSnapshot(snapshot)
	}
	return f
}

func (f *Forge) SetSnapshot(snapshot forge.Snapshot) {
	if index := f.index(snapshot.Repository.ID); index >= 0 {
		f.snapshots[index] = cloneSnapshot(snapshot)
		return
	}
	f.snapshots = append(f.snapshots, cloneSnapshot(snapshot))
}

func (f *Forge) MoveTip(id forge.RepositoryID, branch, tip string) error {
	index, branchIndex, err := f.findBranch(id, branch)
	if err != nil {
		return err
	}
	f.snapshots[index].Branches[branchIndex].Tip = tip
	return nil
}

func (f *Forge) Mutations() []Call {
	return slices.Clone(f.mutations)
}

func (f *Forge) Capabilities() forge.Capabilities {
	return f.capabilities
}

func (f *Forge) Repositories(_ context.Context) ([]forge.Repository, error) {
	if err := f.intercept(Call{Method: MethodRepositories}); err != nil {
		return nil, err
	}
	var repositories []forge.Repository
	for _, snapshot := range f.snapshots {
		repositories = append(repositories, cloneRepository(snapshot.Repository))
	}
	return repositories, nil
}

func (f *Forge) Inspect(_ context.Context, repository forge.Repository) (forge.Snapshot, error) {
	if err := f.intercept(Call{Method: MethodInspect, Repository: repository.ID}); err != nil {
		return forge.Snapshot{}, err
	}
	index, err := f.find(repository.ID)
	if err != nil {
		return forge.Snapshot{}, err
	}
	return cloneSnapshot(f.snapshots[index]), nil
}

func (f *Forge) InspectBranch(_ context.Context, repository forge.Repository, name string) (forge.Snapshot, error) {
	if err := f.intercept(Call{Method: MethodInspectBranch, Repository: repository.ID, Branch: name}); err != nil {
		return forge.Snapshot{}, err
	}
	index, err := f.find(repository.ID)
	if err != nil {
		return forge.Snapshot{}, err
	}
	full := cloneSnapshot(f.snapshots[index])
	snapshot := forge.Snapshot{Repository: full.Repository, Files: full.Files, UpstreamFiles: full.UpstreamFiles}
	for _, branch := range full.Branches {
		if branch.Name == name {
			snapshot.Branches = []forge.Branch{branch}
		}
	}
	return snapshot, nil
}

func (f *Forge) DeleteBranch(_ context.Context, repository forge.Repository, branch forge.Branch) error {
	call := Call{Method: MethodDeleteBranch, Repository: repository.ID, Branch: branch.Name, Tip: branch.Tip}
	if err := f.attempt(call, f.capabilities.DeleteBranch); err != nil {
		return err
	}
	index, branchIndex, err := f.findBranch(repository.ID, branch.Name)
	if err != nil {
		return err
	}
	if f.snapshots[index].Branches[branchIndex].Tip != branch.Tip {
		return forge.ErrTipMoved
	}
	f.snapshots[index].Branches = slices.Delete(f.snapshots[index].Branches, branchIndex, branchIndex+1)
	f.mutations = append(f.mutations, call)
	return nil
}

func (f *Forge) ArchiveRepository(_ context.Context, repository forge.Repository) error {
	call := Call{Method: MethodArchiveRepository, Repository: repository.ID}
	if err := f.attempt(call, f.capabilities.ArchiveRepository); err != nil {
		return err
	}
	index, err := f.findUnchanged(repository)
	if err != nil {
		return err
	}
	f.snapshots[index].Repository.Archived = true
	f.mutations = append(f.mutations, call)
	return nil
}

func (f *Forge) DeleteRepository(_ context.Context, repository forge.Repository) error {
	call := Call{Method: MethodDeleteRepository, Repository: repository.ID}
	if err := f.attempt(call, f.capabilities.DeleteRepository); err != nil {
		return err
	}
	index, err := f.findUnchanged(repository)
	if err != nil {
		return err
	}
	f.snapshots = slices.Delete(f.snapshots, index, index+1)
	f.mutations = append(f.mutations, call)
	return nil
}

func (f *Forge) intercept(call Call) error {
	if f.Intercept == nil {
		return nil
	}
	return f.Intercept(call)
}

func (f *Forge) attempt(call Call, supported bool) error {
	if err := f.intercept(call); err != nil {
		return err
	}
	if !supported {
		return fmt.Errorf("%s: %w", call.Method, ErrUnsupported)
	}
	return nil
}

func (f *Forge) index(id forge.RepositoryID) int {
	return slices.IndexFunc(f.snapshots, func(snapshot forge.Snapshot) bool {
		return snapshot.Repository.ID == id
	})
}

func (f *Forge) find(id forge.RepositoryID) (int, error) {
	index := f.index(id)
	if index < 0 {
		return 0, fmt.Errorf("repository %q: %w", id, ErrNotFound)
	}
	return index, nil
}

func (f *Forge) findUnchanged(expected forge.Repository) (int, error) {
	index, err := f.find(expected.ID)
	if err != nil {
		return 0, err
	}
	if f.snapshots[index].Repository.Revision != expected.Revision {
		return 0, forge.ErrRepositoryChanged
	}
	return index, nil
}

func (f *Forge) findBranch(id forge.RepositoryID, name string) (int, int, error) {
	index, err := f.find(id)
	if err != nil {
		return 0, 0, err
	}
	branchIndex := slices.IndexFunc(f.snapshots[index].Branches, func(branch forge.Branch) bool {
		return branch.Name == name
	})
	if branchIndex < 0 {
		return 0, 0, fmt.Errorf("branch %q of repository %q: %w", name, id, ErrNotFound)
	}
	return index, branchIndex, nil
}
