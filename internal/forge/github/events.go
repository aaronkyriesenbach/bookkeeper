package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const reviewsQuery = `query($owner:String!,$name:String!,$cursor:String){` +
	`repository(owner:$owner,name:$name){pullRequests(first:50,after:$cursor){` +
	`pageInfo{hasNextPage endCursor}` +
	`nodes{number reviews(first:100){pageInfo{hasNextPage} nodes{author{login __typename} submittedAt}}}}}}`

type graphQLReviewedPullRequests struct {
	PageInfo *graphQLPageInfo `json:"pageInfo"`
	Nodes    []struct {
		Number  int `json:"number"`
		Reviews *struct {
			PageInfo *graphQLPageInfo `json:"pageInfo"`
			Nodes    []struct {
				Author *struct {
					Login    string `json:"login"`
					Typename string `json:"__typename"`
				} `json:"author"`
				SubmittedAt *time.Time `json:"submittedAt"`
			} `json:"nodes"`
		} `json:"reviews"`
	} `json:"nodes"`
}

func passiveIssueEvent(kind string) bool {
	return kind == "mentioned" || kind == "subscribed" || kind == "unsubscribed"
}

func issueEventActor(event *gh.IssueEvent) *gh.User {
	var named *gh.User
	switch event.GetEvent() {
	case "assigned", "unassigned":
		named = event.Assigner
	case "review_requested", "review_request_removed":
		named = event.ReviewRequester
	}
	return cmp.Or(named, event.Actor)
}

func (f *Forge) issueAndPullRequestEvents(
	ctx context.Context,
	repository forge.Repository,
	pulls pullRequests,
) ([]forge.Event, error) {
	path := repositoryPath(repository.Owner, repository.Name)
	newest := newestByActor{}
	for _, event := range pulls.opened {
		newest.add(event.Actor, event.At)
	}

	err := f.getPages(ctx, path+"/issues?state=all&per_page=100", func(body []byte) error {
		var page []*gh.Issue
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, issue := range page {
			if err := newest.addStamped(issue.User, issue.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := f.addCommentsAndEvents(ctx, path+"/issues", path+"/pulls", newest); err != nil {
		return nil, err
	}
	if err := f.upstreamDiscussions(ctx, repository.Upstream, pulls.upstreamNumbers, newest); err != nil {
		return nil, err
	}
	if pulls.ownCount > 0 {
		if err := f.reviews(ctx, repository, newest); err != nil {
			return nil, err
		}
	}
	return newest.events(), nil
}

func (f *Forge) upstreamDiscussions(
	ctx context.Context,
	upstream *forge.Upstream,
	numbers []int,
	newest newestByActor,
) error {
	for _, number := range numbers {
		path := repositoryPath(upstream.Owner, upstream.Name)
		issue := path + "/issues/" + strconv.Itoa(number)
		pull := path + "/pulls/" + strconv.Itoa(number)
		if err := f.addCommentsAndEvents(ctx, issue, pull, newest); err != nil {
			return fmt.Errorf("upstream pull request %d: %w", number, err)
		}
		if err := f.addReviews(ctx, pull+"/reviews?per_page=100", newest); err != nil {
			return fmt.Errorf("upstream pull request %d: %w", number, err)
		}
	}
	return nil
}

func (f *Forge) addCommentsAndEvents(ctx context.Context, issues, pulls string, newest newestByActor) error {
	err := f.getPages(ctx, issues+"/comments?per_page=100", func(body []byte) error {
		var page []*gh.IssueComment
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, comment := range page {
			if err := newest.addStamped(comment.User, comment.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	err = f.getPages(ctx, pulls+"/comments?per_page=100", func(body []byte) error {
		var page []*gh.PullRequestComment
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, comment := range page {
			if err := newest.addStamped(comment.User, comment.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return f.getPages(ctx, issues+"/events?per_page=100", func(body []byte) error {
		var page []*gh.IssueEvent
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, event := range page {
			if passiveIssueEvent(event.GetEvent()) {
				continue
			}
			if err := newest.addStamped(issueEventActor(event), event.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
}

func (f *Forge) addReviews(ctx context.Context, path string, newest newestByActor) error {
	return f.getPages(ctx, path, func(body []byte) error {
		var page []*gh.PullRequestReview
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, review := range page {
			if review.SubmittedAt != nil {
				newest.add(actor(review.User), review.SubmittedAt.Time)
			}
		}
		return nil
	})
}

func (f *Forge) reviews(ctx context.Context, repository forge.Repository, newest newestByActor) error {
	var overflowing []int
	err := f.queryPages(ctx, reviewsQuery, repository.Owner, repository.Name,
		func(answer graphQLRepository) (*graphQLPageInfo, error) {
			if answer.PullRequests == nil {
				return nil, errors.New("answer has no pull requests")
			}
			for _, pull := range answer.PullRequests.Nodes {
				if pull.Reviews == nil || pull.Reviews.PageInfo == nil {
					return nil, fmt.Errorf("reviews of pull request %d are missing", pull.Number)
				}
				if pull.Reviews.PageInfo.HasNextPage {
					overflowing = append(overflowing, pull.Number)
					continue
				}
				for _, review := range pull.Reviews.Nodes {
					if review.SubmittedAt == nil {
						continue
					}
					var who forge.Actor
					if review.Author != nil {
						who = forge.Actor{Login: review.Author.Login, IsBot: review.Author.Typename == botType}
					}
					newest.add(who, *review.SubmittedAt)
				}
			}
			return answer.PullRequests.PageInfo, nil
		})
	if err != nil {
		return err
	}
	for _, number := range overflowing {
		path := repositoryPath(repository.Owner, repository.Name) + "/pulls/" + strconv.Itoa(number) + "/reviews?per_page=100"
		if err := f.addReviews(ctx, path, newest); err != nil {
			return err
		}
	}
	return nil
}
