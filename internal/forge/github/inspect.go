package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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

func (f *Forge) InspectBranch(ctx context.Context, repository forge.Repository, name string) (forge.Snapshot, error) {
	snapshot, err := f.inspectBranch(ctx, repository, name)
	if err != nil {
		return forge.Snapshot{}, fmt.Errorf("inspect branch %s of %s/%s: %w", name, repository.Owner, repository.Name, err)
	}
	return snapshot, nil
}

type openedRepository struct {
	detail     *gh.Repository
	path       string
	snapshot   forge.Snapshot
	branches   []listedBranch
	defaultTip string
}

func (f *Forge) inspect(ctx context.Context, expected forge.Repository) (forge.Snapshot, error) {
	opened, err := f.openRepository(ctx, expected)
	if err != nil {
		return forge.Snapshot{}, err
	}
	snapshot := opened.snapshot
	activity, err := f.branchActivity(ctx, opened.path, nil)
	if err != nil {
		return forge.Snapshot{}, err
	}
	pulls, err := f.relatedPullRequests(ctx, opened, opened.branches, f.networkPullRequests)
	if err != nil {
		return forge.Snapshot{}, err
	}
	snapshot.OpenPullRequests = len(pulls.open)
	if snapshot.Branches, err = f.describeBranches(ctx, opened, opened.branches, activity, pulls); err != nil {
		return forge.Snapshot{}, err
	}
	snapshot.IssueAndPullRequestEvents, err = f.issueAndPullRequestEvents(ctx, snapshot.Repository, pulls)
	if err != nil {
		return forge.Snapshot{}, err
	}
	snapshot.DeletedBranchEvents = activity.deletedBranchEvents(opened.branches)
	return snapshot, nil
}

func (f *Forge) inspectBranch(ctx context.Context, expected forge.Repository, name string) (forge.Snapshot, error) {
	opened, err := f.openRepository(ctx, expected)
	if err != nil {
		return forge.Snapshot{}, err
	}
	snapshot := opened.snapshot
	index := slices.IndexFunc(opened.branches, func(b listedBranch) bool { return b.name == name })
	if index < 0 {
		return snapshot, nil
	}
	target := opened.branches[index : index+1]
	activity, err := f.branchActivity(ctx, opened.path, url.Values{"ref": {branchRefPrefix + name}})
	if err != nil {
		return forge.Snapshot{}, err
	}
	network := func(ctx context.Context, repository forge.Repository, pulls *pullRequests) error {
		return f.branchNetworkPullRequests(ctx, repository, name, pulls)
	}
	pulls, err := f.relatedPullRequests(ctx, opened, target, network)
	if err != nil {
		return forge.Snapshot{}, err
	}
	if snapshot.Branches, err = f.describeBranches(ctx, opened, target, activity, pulls); err != nil {
		return forge.Snapshot{}, err
	}
	return snapshot, nil
}

func (f *Forge) openRepository(ctx context.Context, expected forge.Repository) (openedRepository, error) {
	if !strings.EqualFold(expected.Owner, f.account) {
		return openedRepository{}, fmt.Errorf("owner is not %s", f.account)
	}
	detail, err := f.getRepository(ctx, expected.Owner, expected.Name)
	if err != nil {
		return openedRepository{}, err
	}
	repository, err := convertRepository(detail)
	if err != nil {
		return openedRepository{}, err
	}
	if repository.ID != expected.ID || !strings.EqualFold(repository.Owner, f.account) {
		return openedRepository{}, fmt.Errorf("now names repository %s of %s, not %q", repository.ID, repository.Owner, expected.ID)
	}
	if repository.Revision, err = repositoryRevision(detail); err != nil {
		return openedRepository{}, err
	}
	opened := openedRepository{
		detail:   detail,
		path:     repositoryPath(repository.Owner, repository.Name),
		snapshot: forge.Snapshot{Repository: repository},
	}
	if upstream := repository.Upstream; upstream != nil {
		if err := f.readUpstream(ctx, upstream, &opened.snapshot); err != nil {
			return openedRepository{}, err
		}
	}
	if opened.branches, err = f.listBranches(ctx, opened.path); err != nil {
		return openedRepository{}, err
	}
	if len(opened.branches) == 0 {
		return opened, nil
	}
	index := slices.IndexFunc(opened.branches, func(b listedBranch) bool { return b.name == repository.DefaultBranch })
	if index < 0 {
		return openedRepository{}, fmt.Errorf("default branch %q is not listed", repository.DefaultBranch)
	}
	opened.defaultTip = opened.branches[index].tip
	if opened.snapshot.Files, err = f.repositoryFiles(ctx, opened.path); err != nil {
		return openedRepository{}, err
	}
	return opened, nil
}

func (f *Forge) relatedPullRequests(
	ctx context.Context,
	opened openedRepository,
	branches []listedBranch,
	network func(context.Context, forge.Repository, *pullRequests) error,
) (pullRequests, error) {
	repository := opened.snapshot.Repository
	pulls, err := f.pullRequests(ctx, opened.detail, repository)
	if err != nil {
		return pullRequests{}, err
	}
	if repository.Upstream != nil {
		if err := f.upstreamPullRequests(ctx, opened.detail, repository, branches, &pulls); err != nil {
			return pullRequests{}, err
		}
	}
	inNetwork := repository.Fork || opened.detail.ForksCount == nil || *opened.detail.ForksCount > 0
	if inNetwork && len(branches) > 0 {
		if err := network(ctx, repository, &pulls); err != nil {
			return pullRequests{}, err
		}
	}
	return pulls, nil
}

func (f *Forge) describeBranches(
	ctx context.Context,
	opened openedRepository,
	branches []listedBranch,
	activity branchActivity,
	pulls pullRequests,
) ([]forge.Branch, error) {
	repository := opened.snapshot.Repository
	var described []forge.Branch
	heads := map[string]headCommit{}
	rules := rulesReader{forge: f, path: opened.path, public: repository.Visibility == forge.VisibilityPublic}
	for _, listed := range branches {
		head, known := heads[listed.tip]
		if !known {
			var err error
			if head, err = f.headCommit(ctx, opened.path, opened.defaultTip, listed.tip); err != nil {
				return nil, err
			}
			heads[listed.tip] = head
		}
		protected := listed.protected
		if !protected && listed.name != repository.DefaultBranch {
			var err error
			if protected, err = rules.blockDeletion(ctx, listed.name); err != nil {
				return nil, err
			}
		}
		described = append(described, forge.Branch{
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
	return described, nil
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
