package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	gh "github.com/google/go-github/v94/github"
)

const maxPages = 10_000

func repositoryPath(owner, name string) string {
	return "repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func (f *Forge) send(request *http.Request) (body []byte, header http.Header, err error) {
	response, err := f.client.BareDo(request)
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	body, err = io.ReadAll(response.Body)
	if err == nil && len(body) == 0 {
		err = fmt.Errorf("empty answer with status %d", response.StatusCode)
	}
	return body, response.Header, err
}

func (f *Forge) getOne(ctx context.Context, path string, decode func([]byte) error) error {
	request, err := f.client.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	body, _, err := f.send(request)
	if err == nil {
		err = decode(body)
	}
	if err != nil {
		return fmt.Errorf("get %s: %w", path, err)
	}
	return nil
}

func (f *Forge) getPages(ctx context.Context, path string, decode func([]byte) error) error {
	next := path
	visited := map[string]bool{}
	for next != "" {
		if visited[next] || len(visited) == maxPages {
			return fmt.Errorf("get %s: pagination does not finish", path)
		}
		visited[next] = true
		request, err := f.client.NewRequest(ctx, http.MethodGet, next, nil)
		if err != nil {
			return err
		}
		if request.URL.Scheme != f.baseURL.Scheme || request.URL.Host != f.baseURL.Host {
			return fmt.Errorf("get %s: next page is outside the API: %s", path, request.URL.Redacted())
		}
		body, header, err := f.send(request)
		if err == nil {
			err = decode(body)
		}
		if err == nil {
			next, err = nextPage(header)
		}
		if err != nil {
			return fmt.Errorf("get %s: %w", path, err)
		}
	}
	return nil
}

func nextPage(header http.Header) (string, error) {
	for link := range strings.SplitSeq(strings.Join(header.Values("Link"), ","), ",") {
		target, parameters, _ := strings.Cut(strings.TrimSpace(link), ";")
		if !strings.Contains(parameters, `rel="next"`) {
			continue
		}
		target, opened := strings.CutPrefix(target, "<")
		target, closed := strings.CutSuffix(target, ">")
		if !opened || !closed || target == "" {
			return "", fmt.Errorf("unreadable next page link %q", link)
		}
		return target, nil
	}
	return "", nil
}

func errorAnswer(err error) (status int, message string) {
	answer, ok := errors.AsType[*gh.ErrorResponse](err)
	if !ok || answer.Response == nil {
		return 0, ""
	}
	return answer.Response.StatusCode, answer.Message
}

type graphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type graphQLVariables struct {
	Owner  string  `json:"owner"`
	Name   string  `json:"name"`
	Cursor *string `json:"cursor"`
	Ref    string  `json:"ref,omitempty"`
}

type graphQLRequest struct {
	Query     string           `json:"query"`
	Variables graphQLVariables `json:"variables"`
}

type graphQLPageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type graphQLRepository struct {
	PullRequests *graphQLReviewedPullRequests `json:"pullRequests"`
	Refs         *graphQLRefs                 `json:"refs"`
	Ref          *graphQLRef                  `json:"ref"`
}

func (f *Forge) queryPages(
	ctx context.Context,
	query, owner, name string,
	decode func(graphQLRepository) (*graphQLPageInfo, error),
) error {
	variables := graphQLVariables{Owner: owner, Name: name}
	visited := map[string]bool{}
	for {
		repository, err := f.query(ctx, graphQLRequest{Query: query, Variables: variables})
		if err != nil {
			return fmt.Errorf("query %s/%s: %w", owner, name, err)
		}
		page, err := decode(repository)
		if err != nil {
			return fmt.Errorf("query %s/%s: %w", owner, name, err)
		}
		if page == nil {
			return fmt.Errorf("query %s/%s: answer has no page information", owner, name)
		}
		if !page.HasNextPage {
			return nil
		}
		if page.EndCursor == "" || visited[page.EndCursor] || len(visited) == maxPages {
			return fmt.Errorf("query %s/%s: pagination does not finish", owner, name)
		}
		visited[page.EndCursor] = true
		variables.Cursor = &page.EndCursor
	}
}

func (f *Forge) query(ctx context.Context, body graphQLRequest) (graphQLRepository, error) {
	read := context.WithValue(ctx, graphQLQueryKey{}, true)
	request, err := f.client.NewRequest(read, http.MethodPost, "graphql", body)
	if err != nil {
		return graphQLRepository{}, err
	}
	content, _, err := f.send(request)
	if err != nil {
		return graphQLRepository{}, err
	}
	var answer struct {
		Data struct {
			Repository *graphQLRepository `json:"repository"`
		} `json:"data"`
		Errors []graphQLError `json:"errors"`
	}
	if err := json.Unmarshal(content, &answer); err != nil {
		return graphQLRepository{}, err
	}
	if len(answer.Errors) > 0 {
		return graphQLRepository{}, fmt.Errorf("GraphQL: %s: %s", answer.Errors[0].Type, answer.Errors[0].Message)
	}
	if answer.Data.Repository == nil {
		return graphQLRepository{}, errors.New("GraphQL answer has no repository")
	}
	return *answer.Data.Repository, nil
}
