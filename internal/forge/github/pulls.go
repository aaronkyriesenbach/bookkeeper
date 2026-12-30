package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const networkPullRequestsQuery = `query($owner:String!,$name:String!,$cursor:String){` +
	`repository(owner:$owner,name:$name){refs(refPrefix:"refs/heads/",first:50,after:$cursor){` +
	`pageInfo{hasNextPage endCursor}` +
	`nodes{name associatedPullRequests(states:[OPEN],first:50){pageInfo{hasNextPage}` +
	`nodes{number baseRepository{nameWithOwner}}}}}}}`

const branchPullRequestsQuery = `query($owner:String!,$name:String!,$ref:String!){` +
	`repository(owner:$owner,name:$name){ref(qualifiedName:$ref){` +
	`name associatedPullRequests(states:[OPEN],first:50){pageInfo{hasNextPage}` +
	`nodes{number baseRepository{nameWithOwner}}}}}}`

type graphQLRefs struct {
	PageInfo *graphQLPageInfo `json:"pageInfo"`
	Nodes    []graphQLRef     `json:"nodes"`
}

type graphQLRef struct {
	Name                   string `json:"name"`
	AssociatedPullRequests *struct {
		PageInfo *graphQLPageInfo `json:"pageInfo"`
		Nodes    []struct {
			Number         int `json:"number"`
			BaseRepository *struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"baseRepository"`
		} `json:"nodes"`
	} `json:"associatedPullRequests"`
}

type pullRequestKey struct {
	base   string
	number int
}

type pullRequests struct {
	open               map[pullRequestKey]bool
	openHeads          map[string]bool
	openBases          map[string]bool
	mergedIntoDefault  map[string]bool
	mergedIntoUpstream map[string]bool
	opened             []forge.Event
	ownCount           int
	upstreamNumbers    []int
}

func (p *pullRequests) addOpen(base string, number int) {
	p.open[pullRequestKey{base: strings.ToLower(base), number: number}] = true
}

func (p *pullRequests) addOpenFromRef(ref graphQLRef) error {
	associated := ref.AssociatedPullRequests
	if associated == nil || associated.PageInfo == nil || associated.PageInfo.HasNextPage {
		return fmt.Errorf("pull requests of branch %q are incomplete", ref.Name)
	}
	for _, pull := range associated.Nodes {
		base := ""
		if pull.BaseRepository != nil {
			base = pull.BaseRepository.NameWithOwner
		}
		p.addOpen(base, pull.Number)
		p.openHeads[ref.Name] = true
	}
	return nil
}

func (f *Forge) listPullRequests(ctx context.Context, path string, use func(*gh.PullRequest)) error {
	return f.getPages(ctx, path, func(body []byte) error {
		var page []*gh.PullRequest
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, pull := range page {
			state := pull.GetState()
			if pull.Number == nil || (state != "open" && state != "closed") || pull.CreatedAt == nil ||
				pull.GetHead().GetRef() == "" || pull.GetHead().GetSHA() == "" || pull.GetBase().GetRef() == "" {
				return fmt.Errorf("pull request %d is incomplete", pull.GetNumber())
			}
			use(pull)
		}
		return nil
	})
}

func (f *Forge) pullRequests(ctx context.Context, detail *gh.Repository, repository forge.Repository) (pullRequests, error) {
	pulls := pullRequests{
		open:               map[pullRequestKey]bool{},
		openHeads:          map[string]bool{},
		openBases:          map[string]bool{},
		mergedIntoDefault:  map[string]bool{},
		mergedIntoUpstream: map[string]bool{},
	}
	path := repositoryPath(repository.Owner, repository.Name) + "/pulls?state=all&per_page=100"
	err := f.listPullRequests(ctx, path, func(pull *gh.PullRequest) {
		pulls.ownCount++
		pulls.opened = append(pulls.opened, forge.Event{Actor: actor(pull.User), At: pull.CreatedAt.Time})
		if pull.GetState() == "open" {
			pulls.addOpen(repository.Owner+"/"+repository.Name, pull.GetNumber())
			pulls.openBases[pull.GetBase().GetRef()] = true
			if pull.GetHead().GetRepo().GetID() == detail.GetID() {
				pulls.openHeads[pull.GetHead().GetRef()] = true
			}
		}
		if pull.MergedAt != nil && pull.GetBase().GetRef() == repository.DefaultBranch {
			pulls.mergedIntoDefault[pull.GetHead().GetSHA()] = true
		}
	})
	return pulls, err
}

func (f *Forge) upstreamPullRequests(
	ctx context.Context,
	detail *gh.Repository,
	repository forge.Repository,
	branches []listedBranch,
	pulls *pullRequests,
) error {
	upstream := repository.Upstream
	for _, branch := range branches {
		query := url.Values{"state": {"all"}, "per_page": {"100"}, "head": {repository.Owner + ":" + branch.name}}
		path := repositoryPath(upstream.Owner, upstream.Name) + "/pulls?" + query.Encode()
		err := f.listPullRequests(ctx, path, func(pull *gh.PullRequest) {
			head := pull.GetHead()
			if head.GetRepo().GetID() != detail.GetID() || head.GetRef() != branch.name {
				return
			}
			pulls.upstreamNumbers = append(pulls.upstreamNumbers, pull.GetNumber())
			pulls.opened = append(pulls.opened, forge.Event{Actor: actor(pull.User), At: pull.CreatedAt.Time})
			if pull.GetState() == "open" {
				pulls.addOpen(upstream.Owner+"/"+upstream.Name, pull.GetNumber())
				pulls.openHeads[branch.name] = true
			}
			if pull.MergedAt != nil && pull.GetBase().GetRef() == upstream.DefaultBranch && head.GetSHA() == branch.tip {
				pulls.mergedIntoUpstream[branch.name] = true
			}
		})
		if err != nil {
			return fmt.Errorf("upstream pull requests of branch %q: %w", branch.name, err)
		}
	}
	return nil
}

func (f *Forge) networkPullRequests(ctx context.Context, repository forge.Repository, pulls *pullRequests) error {
	return f.queryPages(ctx, networkPullRequestsQuery, repository.Owner, repository.Name,
		func(answer graphQLRepository) (*graphQLPageInfo, error) {
			if answer.Refs == nil {
				return nil, errors.New("answer has no refs")
			}
			for _, ref := range answer.Refs.Nodes {
				if err := pulls.addOpenFromRef(ref); err != nil {
					return nil, err
				}
			}
			return answer.Refs.PageInfo, nil
		})
}

func (f *Forge) branchNetworkPullRequests(
	ctx context.Context,
	repository forge.Repository,
	branch string,
	pulls *pullRequests,
) error {
	answer, err := f.query(ctx, graphQLRequest{
		Query:     branchPullRequestsQuery,
		Variables: graphQLVariables{Owner: repository.Owner, Name: repository.Name, Ref: branchRefPrefix + branch},
	})
	if err == nil && (answer.Ref == nil || answer.Ref.Name != branch) {
		err = errors.New("answer does not describe the ref")
	}
	if err == nil {
		err = pulls.addOpenFromRef(*answer.Ref)
	}
	if err != nil {
		return fmt.Errorf("pull requests of branch %q: %w", branch, err)
	}
	return nil
}
