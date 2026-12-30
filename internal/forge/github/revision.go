package github

import (
	"encoding/json"
	"slices"

	gh "github.com/google/go-github/v94/github"
)

type repositoryState struct {
	PushedAt   *gh.Timestamp `json:"pushedAt"`
	OpenIssues *int          `json:"openIssues"`
	Topics     []string      `json:"topics"`
	Archived   *bool         `json:"archived"`
	Visibility *string       `json:"visibility"`
	Forks      *int          `json:"forks"`
}

func repositoryRevision(detail *gh.Repository) (string, error) {
	encoded, err := json.Marshal(repositoryState{
		PushedAt:   detail.PushedAt,
		OpenIssues: detail.OpenIssuesCount,
		Topics:     slices.Sorted(slices.Values(detail.Topics)),
		Archived:   detail.Archived,
		Visibility: detail.Visibility,
		Forks:      detail.ForksCount,
	})
	return string(encoded), err
}
