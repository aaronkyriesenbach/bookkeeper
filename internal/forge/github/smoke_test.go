package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/policy"
)

const (
	smokeRepositoriesVariable = "BOOKKEEPER_SMOKE_REPOSITORIES"
	smokeBranchComparisons    = 5
)

type readOnlyTransport struct {
	token string
	calls int
}

func (t *readOnlyTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Host != "api.github.com" {
		return nil, fmt.Errorf("refusing request to %s", request.URL.Host)
	}
	request = request.Clone(request.Context())
	switch {
	case request.Method == http.MethodGet:
	case request.Method == http.MethodPost && request.URL.Path == "/graphql":
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		var sent graphQLRequest
		if err := json.Unmarshal(body, &sent); err != nil || !strings.HasPrefix(sent.Query, "query") {
			return nil, fmt.Errorf("refusing GraphQL request that is not a query")
		}
		request.Body = io.NopCloser(bytes.NewReader(body))
	default:
		return nil, fmt.Errorf("refusing %s %s", request.Method, request.URL.Path)
	}
	request.Header.Set("Authorization", "Bearer "+t.token)
	t.calls++
	return http.DefaultTransport.RoundTrip(request)
}

func TestSmokeInspectLiveRepositories(t *testing.T) {
	names := os.Getenv(smokeRepositoriesVariable)
	token := os.Getenv("GH_TOKEN")
	if names == "" || token == "" {
		t.Skipf("set %s=owner/name,... and GH_TOKEN to read live repositories", smokeRepositoriesVariable)
	}
	settings, err := config.Parse([]byte("forge: {type: github, accounts: [{name: smoke, appId: 1, privateKeyFile: unused}]}"))
	if err != nil {
		t.Fatal(err)
	}
	for full := range strings.SplitSeq(names, ",") {
		t.Run(full, func(t *testing.T) { smokeRepository(t, settings, token, full) })
	}
}

func smokeRepository(t *testing.T, settings config.Config, token, full string) {
	owner, name, _ := strings.Cut(full, "/")
	counting := &readOnlyTransport{token: token}
	options := Options{Transport: counting}.withDefaults()
	connected, err := newForge(owner, options.BaseURL, options.retrying(options.deadlined()))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	detail, err := connected.getRepository(ctx, owner, name)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := convertRepository(detail)
	if err != nil {
		t.Fatal(err)
	}

	counting.calls = 0
	started := time.Now()
	snapshot, err := connected.Inspect(ctx, listed)
	if err != nil {
		t.Fatalf("after %d calls: %v", counting.calls, err)
	}
	t.Logf("API calls: %d in %s", counting.calls, time.Since(started).Round(time.Millisecond))

	repository := snapshot.Repository
	upstream := ""
	if repository.Upstream != nil {
		upstream = fmt.Sprintf(" upstream=%s/%s@%s", repository.Upstream.Owner, repository.Upstream.Name, repository.Upstream.DefaultBranch)
	}
	t.Logf("visibility=%s fork=%t archived=%t default=%s created=%s%s", repository.Visibility, repository.Fork,
		repository.Archived, repository.DefaultBranch, repository.CreatedAt.Format(time.DateOnly), upstream)
	t.Logf("open pull requests=%d files=%d upstream files=%d events=%d deleted branch events=%d",
		snapshot.OpenPullRequests, len(snapshot.Files), len(snapshot.UpstreamFiles), len(snapshot.IssueAndPullRequestEvents),
		len(snapshot.DeletedBranchEvents))
	for _, event := range snapshot.IssueAndPullRequestEvents {
		t.Logf("event %s bot=%t %s", event.Actor.Login, event.Actor.IsBot, event.At.Format(time.DateOnly))
	}

	repositoryConfig, err := config.ResolveRepositoryFiles(snapshot.Files, snapshot.UpstreamFiles)
	if err != nil {
		t.Fatal(err)
	}
	input := policy.Input{Snapshot: snapshot, RepositoryConfig: repositoryConfig, Now: time.Now()}
	verdict := policy.JudgeRepository(input, settings.RepositorySettingsFor(repository), time.Time{})
	t.Logf("REPOSITORY %s (%s) last activity %s", verdict.Status, verdict.Reason, verdict.LastActivity.Format(time.DateOnly))

	shown := 0
	totals := map[string]int{}
	for _, branch := range snapshot.Branches {
		verdict := policy.JudgeBranch(input, branch, settings.BranchSettingsFor(repository, branch.Name), time.Time{})
		summary := strings.TrimSpace(string(verdict.Status) + " " + string(verdict.Reason))
		totals[summary]++
		interesting := verdict.Status == policy.StatusStale || branch.OpenPullRequestHead || branch.OpenPullRequestBase
		if !interesting {
			if shown >= 8 {
				continue
			}
			shown++
		}
		t.Logf("branch %s %.7s: %s; last %s; head %q bot=%t %s; pushes=%d creations=%d; protected=%t head=%t base=%t merged=%+v",
			branch.Name, branch.Tip, summary, verdict.LastActivity.Format(time.DateOnly),
			branch.HeadAuthor.Login, branch.HeadAuthor.IsBot, branch.HeadAuthoredAt.Format(time.DateOnly),
			len(branch.Pushes), len(branch.Creations), branch.Protected,
			branch.OpenPullRequestHead, branch.OpenPullRequestBase, branch.Merged)
	}
	t.Logf("%d branches: %v", len(snapshot.Branches), totals)
	smokeInspectBranches(ctx, t, connected, counting, snapshot)
}

func smokeInspectBranches(
	ctx context.Context,
	t *testing.T,
	connected *Forge,
	counting *readOnlyTransport,
	full forge.Snapshot,
) {
	compared := 0
	for _, branch := range full.Branches {
		if compared == smokeBranchComparisons || len(branch.Pushes)+len(branch.Creations) == 0 {
			continue
		}
		compared++
		counting.calls = 0
		targeted, err := connected.InspectBranch(ctx, full.Repository, branch.Name)
		if err != nil {
			t.Fatalf("InspectBranch(%s) after %d calls: %v", branch.Name, counting.calls, err)
		}
		t.Logf("InspectBranch(%s): %d calls", branch.Name, counting.calls)
		if !reflect.DeepEqual(targeted.Branches, []forge.Branch{branch}) {
			t.Errorf("InspectBranch(%s) = %+v, Inspect has %+v", branch.Name, targeted.Branches, branch)
		}
	}
	t.Logf("InspectBranch compared with Inspect on %d branches with recorded activity", compared)
}
