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
	"time"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const (
	noCommonAncestorPrefix = "No common ancestor between"
	rulesetsNotOnPlan      = "make this repository public to enable this feature"
)

type listedBranch struct {
	name      string
	tip       string
	protected bool
}

func (f *Forge) listBranches(ctx context.Context, path string) ([]listedBranch, error) {
	var branches []listedBranch
	seen := map[string]bool{}
	err := f.getPages(ctx, path+"/branches?per_page=100", func(body []byte) error {
		var page []*gh.Branch
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, branch := range page {
			name, tip := branch.GetName(), branch.GetCommit().GetSHA()
			if name == "" || tip == "" || branch.Protected == nil || seen[name] {
				return fmt.Errorf("branch %q is incomplete or listed twice", name)
			}
			seen[name] = true
			branches = append(branches, listedBranch{name: name, tip: tip, protected: *branch.Protected})
		}
		return nil
	})
	return branches, err
}

type headCommit struct {
	author             forge.Actor
	authoredAt         time.Time
	containedInDefault bool
}

func (f *Forge) headCommit(ctx context.Context, path, defaultTip, tip string) (headCommit, error) {
	commit, contained, err := f.compareWithDefault(ctx, path, defaultTip, tip)
	if err != nil {
		return headCommit{}, err
	}
	if commit == nil {
		commit = &gh.RepositoryCommit{}
		err := f.getOne(ctx, path+"/commits/"+url.PathEscape(tip), func(body []byte) error {
			return json.Unmarshal(body, commit)
		})
		if err != nil {
			return headCommit{}, err
		}
		if commit.GetSHA() != tip {
			return headCommit{}, fmt.Errorf("asked for commit %s, got %q", tip, commit.GetSHA())
		}
	}
	authored := commit.GetCommit().GetAuthor().GetDate()
	if authored.IsZero() {
		return headCommit{}, fmt.Errorf("commit %s has no author date", tip)
	}
	return headCommit{author: actor(commit.Author), authoredAt: authored.Time, containedInDefault: contained}, nil
}

func (f *Forge) compareWithDefault(ctx context.Context, path, defaultTip, tip string) (*gh.RepositoryCommit, bool, error) {
	var comparison gh.CommitsComparison
	spec := url.PathEscape(defaultTip) + "..." + url.PathEscape(tip)
	err := f.getOne(ctx, path+"/compare/"+spec, func(body []byte) error {
		return json.Unmarshal(body, &comparison)
	})
	if status, message := errorAnswer(err); status == http.StatusNotFound && strings.HasPrefix(message, noCommonAncestorPrefix) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var contained bool
	switch comparison.GetStatus() {
	case "identical", "behind":
		contained = true
	case "ahead", "diverged":
	default:
		return nil, false, fmt.Errorf("compare %s: unknown status %q", spec, comparison.GetStatus())
	}
	candidates := append(comparison.Commits, comparison.MergeBaseCommit)
	index := slices.IndexFunc(candidates, func(c *gh.RepositoryCommit) bool { return c.GetSHA() == tip })
	if index < 0 {
		return nil, contained, nil
	}
	return candidates[index], contained, nil
}

type rulesReader struct {
	forge       *Forge
	path        string
	public      bool
	unavailable bool
}

func (r *rulesReader) blockDeletion(ctx context.Context, branch string) (bool, error) {
	if r.unavailable {
		return false, nil
	}
	blocked := false
	path := r.path + "/rules/branches/" + url.PathEscape(branch) + "?per_page=100"
	err := r.forge.getPages(ctx, path, func(body []byte) error {
		var page gh.BranchRules
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		blocked = blocked || len(page.Deletion) > 0
		return nil
	})
	status, message := errorAnswer(err)
	if !r.public && status == http.StatusForbidden && strings.Contains(message, rulesetsNotOnPlan) {
		r.unavailable = true
		return false, nil
	}
	if err != nil {
		return false, errors.Join(fmt.Errorf("rules of branch %q", branch), err)
	}
	return blocked, nil
}
