package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

func (f *Forge) Inspect(ctx context.Context, repository forge.Repository) (forge.Snapshot, error) {
	snapshot, err := f.inspect(ctx, repository)
	if err != nil {
		return forge.Snapshot{}, fmt.Errorf("inspect %s/%s: %w", repository.Owner, repository.Name, err)
	}
	return snapshot, nil
}

func (f *Forge) inspect(ctx context.Context, expected forge.Repository) (forge.Snapshot, error) {
	if !strings.EqualFold(expected.Owner, f.account) {
		return forge.Snapshot{}, fmt.Errorf("owner is not %s", f.account)
	}
	detail, err := f.getRepository(ctx, expected.Owner, expected.Name)
	if err != nil {
		return forge.Snapshot{}, err
	}
	repository, err := convertRepository(detail)
	if err != nil {
		return forge.Snapshot{}, err
	}
	if repository.ID != expected.ID || !strings.EqualFold(repository.Owner, f.account) {
		return forge.Snapshot{}, fmt.Errorf("now names repository %s of %s, not %q", repository.ID, repository.Owner, expected.ID)
	}
	snapshot := forge.Snapshot{Repository: repository}
	if upstream := repository.Upstream; upstream != nil {
		if err := f.readUpstream(ctx, upstream, &snapshot); err != nil {
			return forge.Snapshot{}, err
		}
	}

	path := repositoryPath(repository.Owner, repository.Name)
	branches, err := f.listBranches(ctx, path)
	if err != nil {
		return forge.Snapshot{}, err
	}
	var defaultTip string
	if len(branches) > 0 {
		index := slices.IndexFunc(branches, func(b listedBranch) bool { return b.name == repository.DefaultBranch })
		if index < 0 {
			return forge.Snapshot{}, fmt.Errorf("default branch %q is not listed", repository.DefaultBranch)
		}
		defaultTip = branches[index].tip
		if snapshot.Files, err = f.repositoryFiles(ctx, path); err != nil {
			return forge.Snapshot{}, err
		}
	}

	activity, err := f.branchActivity(ctx, path)
	if err != nil {
		return forge.Snapshot{}, err
	}
	pulls, err := f.pullRequests(ctx, detail, repository)
	if err != nil {
		return forge.Snapshot{}, err
	}
	if repository.Upstream != nil {
		if err := f.upstreamPullRequests(ctx, detail, repository, branches, &pulls); err != nil {
			return forge.Snapshot{}, err
		}
	}
	inNetwork := repository.Fork || detail.ForksCount == nil || *detail.ForksCount > 0
	if inNetwork && len(branches) > 0 {
		if err := f.networkPullRequests(ctx, repository, &pulls); err != nil {
			return forge.Snapshot{}, err
		}
	}
	snapshot.OpenPullRequests = len(pulls.open)

	heads := map[string]headCommit{}
	rules := rulesReader{forge: f, path: path, public: repository.Visibility == forge.VisibilityPublic}
	for _, listed := range branches {
		head, known := heads[listed.tip]
		if !known {
			if head, err = f.headCommit(ctx, path, defaultTip, listed.tip); err != nil {
				return forge.Snapshot{}, err
			}
			heads[listed.tip] = head
		}
		protected := listed.protected
		if !protected && listed.name != repository.DefaultBranch {
			if protected, err = rules.blockDeletion(ctx, listed.name); err != nil {
				return forge.Snapshot{}, err
			}
		}
		snapshot.Branches = append(snapshot.Branches, forge.Branch{
			Name:                listed.name,
			Tip:                 listed.tip,
			HeadAuthor:          head.author,
			HeadAuthoredAt:      head.authoredAt,
			Pushes:              activity.pushes[listed.name].events(),
			Creations:           activity.creations[listed.name].events(),
			Default:             listed.name == repository.DefaultBranch,
			Protected:           protected,
			OpenPullRequestHead: pulls.openHeads[listed.name],
			OpenPullRequestBase: pulls.openBases[listed.name],
			Merged: forge.MergeStatus{
				ContainedInDefault:                         head.containedInDefault,
				HeadOfPullRequestMergedIntoDefault:         pulls.mergedIntoDefault[listed.tip],
				HeadOfPullRequestMergedIntoUpstreamDefault: pulls.mergedIntoUpstream[listed.name],
			},
		})
	}

	if snapshot.IssueAndPullRequestEvents, err = f.issueAndPullRequestEvents(ctx, repository, pulls); err != nil {
		return forge.Snapshot{}, err
	}
	snapshot.DeletedBranchEvents = activity.deletedBranchEvents(branches)
	return snapshot, nil
}

func (f *Forge) readUpstream(ctx context.Context, upstream *forge.Upstream, snapshot *forge.Snapshot) error {
	detail, err := f.getRepository(ctx, upstream.Owner, upstream.Name)
	if err != nil {
		return fmt.Errorf("upstream: %w", err)
	}
	if detail.GetDefaultBranch() == "" {
		return errors.New("upstream has no default branch")
	}
	upstream.DefaultBranch = detail.GetDefaultBranch()
	snapshot.UpstreamFiles, err = f.repositoryFiles(ctx, repositoryPath(upstream.Owner, upstream.Name))
	return err
}

func (f *Forge) repositoryFiles(ctx context.Context, path string) ([]forge.RepositoryFile, error) {
	var files []forge.RepositoryFile
	for _, name := range []string{forge.RepositoryFileName, forge.HiddenRepositoryFileName} {
		var file gh.RepositoryContent
		err := f.getOne(ctx, path+"/contents/"+name, func(body []byte) error {
			return json.Unmarshal(body, &file)
		})
		if status, _ := errorAnswer(err); status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		if file.GetType() != "file" {
			return nil, fmt.Errorf("%s is a %q, not a file", name, file.GetType())
		}
		content, err := file.GetContent()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		files = append(files, forge.RepositoryFile{Name: name, Content: []byte(content)})
	}
	return files, nil
}
