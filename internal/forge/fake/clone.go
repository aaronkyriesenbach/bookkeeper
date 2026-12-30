package fake

import (
	"slices"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

func cloneSnapshot(snapshot forge.Snapshot) forge.Snapshot {
	snapshot.Repository = cloneRepository(snapshot.Repository)
	snapshot.Branches = slices.Clone(snapshot.Branches)
	for i := range snapshot.Branches {
		snapshot.Branches[i].Pushes = slices.Clone(snapshot.Branches[i].Pushes)
		snapshot.Branches[i].Creations = slices.Clone(snapshot.Branches[i].Creations)
	}
	snapshot.IssueAndPullRequestEvents = slices.Clone(snapshot.IssueAndPullRequestEvents)
	snapshot.DeletedBranchEvents = slices.Clone(snapshot.DeletedBranchEvents)
	snapshot.Files = cloneFiles(snapshot.Files)
	snapshot.UpstreamFiles = cloneFiles(snapshot.UpstreamFiles)
	return snapshot
}

func cloneRepository(repository forge.Repository) forge.Repository {
	repository.Topics = slices.Clone(repository.Topics)
	if repository.Upstream != nil {
		upstream := *repository.Upstream
		repository.Upstream = &upstream
	}
	if repository.Creator != nil {
		creator := *repository.Creator
		repository.Creator = &creator
	}
	if repository.ForkCount != nil {
		forks := *repository.ForkCount
		repository.ForkCount = &forks
	}
	return repository
}

func cloneFiles(files []forge.RepositoryFile) []forge.RepositoryFile {
	files = slices.Clone(files)
	for i := range files {
		files[i].Content = slices.Clone(files[i].Content)
	}
	return files
}
