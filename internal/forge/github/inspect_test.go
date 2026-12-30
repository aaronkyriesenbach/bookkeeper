package github_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

type world struct {
	*fakeGitHub
	upstream *fakeRepository
	fork     *fakeRepository
}

func forkWorld(t *testing.T) world {
	t.Helper()
	fake := newFakeGitHub(t)
	upstream := newRepository(9, "bob/tool")
	upstream.repository.DefaultBranch = new("trunk")
	fork := newRepository(2, "alice/tool").forkOf(upstream)
	stranger := newRepository(8, "carol/tool").forkOf(upstream)

	fork.branch("main", "sha-main", "identical", user("alice"), 10)
	fork.branch("contained", "sha-contained", "behind", botUser("renovate[bot]"), 11)
	fork.branch("squashed", "sha-squashed", "diverged", nil, 12)
	fork.branch("to-upstream", "sha-up", "ahead", user("alice"), 13)
	fork.branch("feature/open", "sha-open", "ahead", user("alice"), 14)
	fork.branch("base-of-open", "sha-base", "diverged", user("alice"), 15)
	fork.branch("into-feature", "sha-into", "ahead", user("alice"), 16)

	fork.activityBy("push", "contained", user("alice"), 20)
	fork.activityBy("force_push", "contained", user("alice"), 30)
	fork.activityBy("pr_merge", "contained", botUser("renovate[bot]"), 31)
	fork.activityBy("merge_queue_merge", "contained", user("dave"), 22)
	fork.activityBy("branch_creation", "contained", user("alice"), 5)
	fork.activityBy("branch_deletion", "contained", user("alice"), 99)
	fork.activityBy("push", "gone", user("alice"), 98)
	fork.activityBy("branch_creation", "gone", user("niaj"), 97)
	fork.activityBy("branch_deletion", "gone", botUser("renovate[bot]"), 96)
	fork.activityBy("branch_deletion", "long/gone", user("olivia"), 95)
	fork.activityBy("push", "squashed", nil, 21)

	fork.pulls = []*gh.PullRequest{
		mergedPull(pull(1, fork, "squashed", "sha-squashed", fork, "main")),
		pull(2, stranger, "patch", "sha-patch", fork, "base-of-open"),
		pull(3, fork, "feature/open", "sha-open", fork, "main"),
		mergedPull(pull(4, fork, "into-feature", "sha-into", fork, "base-of-open")),
		closedPull(pull(5, fork, "into-feature", "sha-into", fork, "main")),
	}
	upstream.pulls = []*gh.PullRequest{
		mergedPull(pull(11, fork, "to-upstream", "sha-up", upstream, "trunk")),
		pull(12, fork, "feature/open", "sha-open", upstream, "trunk"),
		mergedPull(pull(13, fork, "into-feature", "sha-into", upstream, "release")),
		pull(14, stranger, "squashed", "sha-stranger", upstream, "trunk"),
	}
	upstream.pulls[2].User = user("mallory")
	upstream.pulls[2].CreatedAt = stamp(50)
	upstream.pulls[3].User = user("oscar")
	upstream.pulls[3].CreatedAt = stamp(51)

	fork.issues = []*gh.Issue{
		{Number: new(3), User: user("erin"), CreatedAt: stamp(40)},
		{Number: new(2), User: user("alice"), CreatedAt: stamp(39)},
	}
	fork.issueComments = []*gh.IssueComment{
		{User: botUser("renovate[bot]"), CreatedAt: stamp(70)},
		{User: user("frank"), CreatedAt: stamp(41)},
		{User: user("frank"), CreatedAt: stamp(33)},
	}
	fork.reviewComments = []*gh.PullRequestComment{{User: user("grace"), CreatedAt: stamp(42)}}
	fork.issueEvents = []*gh.IssueEvent{
		{Event: new("closed"), Actor: user("heidi"), CreatedAt: stamp(43)},
		{Event: new("mentioned"), Actor: user("ivan"), CreatedAt: stamp(90)},
		{Event: new("subscribed"), Actor: user("ivan"), CreatedAt: stamp(91)},
		{Event: new("labeled"), Actor: nil, CreatedAt: stamp(3)},
	}
	fork.reviews[3] = []*gh.PullRequestReview{
		{User: user("judy"), SubmittedAt: stamp(44)},
		{User: botUser("copilot"), SubmittedAt: stamp(45)},
		{User: user("alice")},
	}

	merged := &gh.IssueEvent{Event: new("merged"), Actor: user("maintainer"), CreatedAt: stamp(80)}
	assigned := &gh.IssueEvent{Event: new("assigned"), Actor: user("assignee"), Assigner: user("peggy"), CreatedAt: stamp(79)}
	requested := &gh.IssueEvent{
		Event: new("review_requested"), Actor: user("reviewer"), ReviewRequester: user("quinn"), CreatedAt: stamp(78),
	}
	upstream.threadEvents[11] = []*gh.IssueEvent{
		merged, assigned, requested,
		{Event: new("mentioned"), Actor: user("ivan"), CreatedAt: stamp(92)},
		{Event: new("subscribed"), Actor: user("ivan"), CreatedAt: stamp(93)},
		{Event: new("unsubscribed"), Actor: user("ivan"), CreatedAt: stamp(94)},
	}
	upstream.threadComments[12] = []*gh.IssueComment{
		{User: user("rupert"), CreatedAt: stamp(77)},
		{User: botUser("ci[bot]"), CreatedAt: stamp(76)},
	}
	upstream.threadReviewComments[13] = []*gh.PullRequestComment{{User: user("sybil"), CreatedAt: stamp(75)}}
	upstream.reviews[12] = []*gh.PullRequestReview{
		{User: user("trent"), SubmittedAt: stamp(74)},
		{User: botUser("sonar[bot]"), SubmittedAt: stamp(73)},
		{User: user("pending")},
	}
	upstream.threadEvents[14] = []*gh.IssueEvent{{Event: new("closed"), Actor: user("victor"), CreatedAt: stamp(99)}}

	fork.rules["contained"] = []string{"pull_request", "non_fast_forward"}
	fork.rules["squashed"] = []string{"required_signatures", "deletion"}
	fork.rules["feature/open"] = []string{"deletion"}

	fork.files["bookkeeper.yaml"] = "ignore: false\n"
	upstream.files[".bookkeeper.yaml"] = "ignore: true\n"

	fake.add(fork, upstream)
	return world{fakeGitHub: fake, upstream: upstream, fork: fork}
}

func forkSnapshot() forge.Snapshot {
	alice := forge.Actor{Login: "alice"}
	renovate := forge.Actor{Login: "renovate[bot]", IsBot: true}
	at := func(actor forge.Actor, n int) forge.Event { return forge.Event{Actor: actor, At: day(n)} }
	return forge.Snapshot{
		Repository: forge.Repository{
			ID: "2", Owner: "alice", Name: "tool", Visibility: forge.VisibilityPublic, Fork: true,
			Upstream:      &forge.Upstream{Owner: "bob", Name: "tool", DefaultBranch: "trunk"},
			DefaultBranch: "main", CreatedAt: day(1),
			Creator: &alice, ForkCount: new(0),
		},
		Branches: []forge.Branch{
			{
				Name: "main", Tip: "sha-main", Default: true, HeadAuthor: alice, HeadAuthoredAt: day(10),
				OpenPullRequestBase: true,
				Merged:              forge.MergeStatus{ContainedInDefault: true},
			},
			{
				Name: "contained", Tip: "sha-contained", HeadAuthor: renovate, HeadAuthoredAt: day(11),
				Pushes:    []forge.Event{at(renovate, 31), at(alice, 30), at(forge.Actor{Login: "dave"}, 22)},
				Creations: []forge.Event{at(alice, 5)},
				Merged:    forge.MergeStatus{ContainedInDefault: true},
			},
			{
				Name: "squashed", Tip: "sha-squashed", HeadAuthoredAt: day(12),
				Pushes:    []forge.Event{at(forge.Actor{}, 21)},
				Protected: true,
				Merged:    forge.MergeStatus{HeadOfPullRequestMergedIntoDefault: true},
			},
			{
				Name: "to-upstream", Tip: "sha-up", HeadAuthor: alice, HeadAuthoredAt: day(13),
				Merged: forge.MergeStatus{HeadOfPullRequestMergedIntoUpstreamDefault: true},
			},
			{
				Name: "feature/open", Tip: "sha-open", HeadAuthor: alice, HeadAuthoredAt: day(14),
				Protected: true, OpenPullRequestHead: true,
			},
			{
				Name: "base-of-open", Tip: "sha-base", HeadAuthor: alice, HeadAuthoredAt: day(15),
				OpenPullRequestBase: true,
			},
			{Name: "into-feature", Tip: "sha-into", HeadAuthor: alice, HeadAuthoredAt: day(16)},
		},
		OpenPullRequests: 3,
		IssueAndPullRequestEvents: []forge.Event{
			at(forge.Actor{Login: "maintainer"}, 80),
			at(forge.Actor{Login: "peggy"}, 79),
			at(forge.Actor{Login: "quinn"}, 78),
			at(forge.Actor{Login: "rupert"}, 77),
			at(forge.Actor{Login: "ci[bot]", IsBot: true}, 76),
			at(forge.Actor{Login: "sybil"}, 75),
			at(forge.Actor{Login: "trent"}, 74),
			at(forge.Actor{Login: "sonar[bot]", IsBot: true}, 73),
			at(renovate, 70),
			at(forge.Actor{Login: "mallory"}, 50),
			at(forge.Actor{Login: "copilot", IsBot: true}, 45),
			at(forge.Actor{Login: "judy"}, 44),
			at(forge.Actor{Login: "heidi"}, 43),
			at(forge.Actor{Login: "grace"}, 42),
			at(forge.Actor{Login: "frank"}, 41),
			at(forge.Actor{Login: "erin"}, 40),
			at(alice, 39),
			at(forge.Actor{}, 3),
		},
		DeletedBranchEvents: []forge.Event{
			at(alice, 99),
			at(forge.Actor{Login: "niaj"}, 97),
			at(renovate, 96),
			at(forge.Actor{Login: "olivia"}, 95),
		},
		Files:         []forge.RepositoryFile{{Name: forge.RepositoryFileName, Content: []byte("ignore: false\n")}},
		UpstreamFiles: []forge.RepositoryFile{{Name: forge.HiddenRepositoryFileName, Content: []byte("ignore: true\n")}},
	}
}

func withoutRevision(t *testing.T, snapshot forge.Snapshot) forge.Snapshot {
	t.Helper()
	if snapshot.Repository.Revision == "" {
		t.Error("snapshot has no revision")
	}
	snapshot.Repository.Revision = ""
	return snapshot
}

func inspectFork(t *testing.T, w world) (forge.Snapshot, error) {
	t.Helper()
	connected := w.connect(&sleeps{})
	return connected.Inspect(context.Background(), listed(w.fork))
}

func TestInspectFork(t *testing.T) {
	for _, pageSize := range []int{100, 2, 1} {
		w := forkWorld(t)
		w.pageSize = pageSize

		got, err := inspectFork(t, w)
		if err != nil {
			t.Fatalf("page size %d: Inspect(): %v", pageSize, err)
		}

		got = withoutRevision(t, got)
		want := forkSnapshot()
		if !reflect.DeepEqual(got.Repository, want.Repository) {
			t.Errorf("page size %d: repository = %+v, want %+v", pageSize, got.Repository, want.Repository)
		}
		if len(got.Branches) != len(want.Branches) {
			t.Fatalf("page size %d: branches = %+v", pageSize, got.Branches)
		}
		for i := range want.Branches {
			if !reflect.DeepEqual(got.Branches[i], want.Branches[i]) {
				t.Errorf("page size %d: branch = %+v, want %+v", pageSize, got.Branches[i], want.Branches[i])
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("page size %d: Inspect() = %+v, want %+v", pageSize, got, want)
		}
	}
}

func TestInspectReadsNoThreadsOfOtherPeoplesUpstreamPullRequests(t *testing.T) {
	w := forkWorld(t)

	if _, err := inspectFork(t, w); err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	if got := w.count("GET /repos/bob/tool/issues/14/") + w.count("GET /repos/bob/tool/pulls/14/"); got != 0 {
		t.Errorf("calls = %v, want none for pull request 14", w.calls())
	}
}

func TestInspectFailsClosedWhenAnyRequestFails(t *testing.T) {
	for _, pageSize := range []int{100, 1} {
		w := forkWorld(t)
		w.pageSize = pageSize
		connected := w.connect(&sleeps{})
		if _, err := connected.Inspect(context.Background(), listed(w.fork)); err != nil {
			t.Fatalf("Inspect(): %v", err)
		}
		requests := w.calls()

		for _, path := range []string{
			"GET /repos/alice/tool", "GET /repos/bob/tool", "/branches", "/activity", "/pulls?", "head=alice",
			"/pulls/comments", "/issues?", "/issues/comments", "/issues/events", "/compare/", "/commits/",
			"/rules/branches/", "/contents/", "pullRequests(", "refs(",
			"/repos/bob/tool/issues/11/events", "/repos/bob/tool/issues/11/comments",
			"/repos/bob/tool/pulls/11/comments", "/repos/bob/tool/pulls/11/reviews",
			"/repos/bob/tool/issues/12/events", "/repos/bob/tool/issues/13/events",
		} {
			requested := false
			for _, request := range requests {
				requested = requested || strings.Contains(request, path)
			}
			if !requested && path != "/commits/" {
				t.Errorf("page size %d: no request contains %q", pageSize, path)
			}
		}

		for _, target := range requests {
			for _, status := range []int{http.StatusInternalServerError, http.StatusForbidden, http.StatusNotFound} {
				if status == http.StatusNotFound && strings.Contains(target, "/contents/") {
					continue
				}
				w.intercept = func(key string, _ *http.Request) *response {
					if key != target {
						return nil
					}
					return errorResponse(status, "Not Found")
				}

				got, err := connected.Inspect(context.Background(), listed(w.fork))

				if err == nil {
					t.Errorf("page size %d: %d from %s: Inspect() succeeded", pageSize, status, target)
				}
				if !reflect.DeepEqual(got, forge.Snapshot{}) {
					t.Errorf("page size %d: %d from %s: Inspect() returned a partial snapshot", pageSize, status, target)
				}
			}
		}
		w.intercept = nil
	}
}

func TestInspectFailsClosedOnUnreadableAnswers(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(world)
	}{
		{
			name: "next page link leads back to the same page",
			prepare: func(w world) {
				w.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, "GET /repos/alice/tool/issues/events") {
						return nil
					}
					link := "<" + w.server.URL + "/repos/alice/tool/issues/events?per_page=100>; rel=\"next\""
					return &response{status: http.StatusOK, header: map[string]string{"Link": link}, body: "[]"}
				}
			},
		},
		{
			name: "next page link leaves the API",
			prepare: func(w world) {
				w.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, "GET /repos/alice/tool/issues/events") {
						return nil
					}
					link := `<http://elsewhere.invalid/events?page=2>; rel="next"`
					return &response{status: http.StatusOK, header: map[string]string{"Link": link}, body: "[]"}
				}
			},
		},
		{
			name: "truncated body",
			prepare: func(w world) {
				w.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, "GET /repos/alice/tool/branches") {
						return nil
					}
					return &response{status: http.StatusOK, body: `[{"name":"main"`}
				}
			},
		},
		{
			name:    "branch without protection flag",
			prepare: func(w world) { w.fork.branches[1].Protected = nil },
		},
		{
			name:    "branch without tip",
			prepare: func(w world) { w.fork.branches[1].Commit = nil },
		},
		{
			name:    "default branch missing from the listing",
			prepare: func(w world) { w.fork.branches = w.fork.branches[1:] },
		},
		{
			name:    "commit without author date",
			prepare: func(w world) { w.fork.commits["sha-up"].Commit.Author.Date = nil },
		},
		{
			name:    "unknown comparison status",
			prepare: func(w world) { w.fork.compare["sha-up"] = "" },
		},
		{
			name:    "activity without timestamp",
			prepare: func(w world) { w.fork.activity[0].Timestamp = nil },
		},
		{
			name:    "comment without timestamp",
			prepare: func(w world) { w.fork.issueComments[0].CreatedAt = nil },
		},
		{
			name:    "upstream comment without timestamp",
			prepare: func(w world) { w.upstream.threadComments[12][0].CreatedAt = nil },
		},
		{
			name:    "upstream review comment without timestamp",
			prepare: func(w world) { w.upstream.threadReviewComments[13][0].CreatedAt = nil },
		},
		{
			name:    "upstream issue event without timestamp",
			prepare: func(w world) { w.upstream.threadEvents[11][0].CreatedAt = nil },
		},
		{
			name: "truncated upstream reviews",
			prepare: func(w world) {
				w.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, "GET /repos/bob/tool/pulls/12/reviews") {
						return nil
					}
					return &response{status: http.StatusOK, body: `[{"submitted_at"`}
				}
			},
		},
		{
			name: "upstream next page link leads back to the same page",
			prepare: func(w world) {
				w.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, "GET /repos/bob/tool/issues/11/events") {
						return nil
					}
					link := "<" + w.server.URL + "/repos/bob/tool/issues/11/events?per_page=100>; rel=\"next\""
					return &response{status: http.StatusOK, header: map[string]string{"Link": link}, body: "[]"}
				}
			},
		},
		{
			name:    "unknown pull request state",
			prepare: func(w world) { w.fork.pulls[0].State = nil },
		},
		{
			name: "GraphQL errors alongside data",
			prepare: func(w world) {
				w.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, "POST /graphql") {
						return nil
					}
					return &response{status: http.StatusOK, body: `{"data":{"repository":{` +
						`"refs":{"pageInfo":{"hasNextPage":false},"nodes":[]},` +
						`"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}},` +
						`"errors":[{"type":"FORBIDDEN","message":"nope"}]}`}
				}
			},
		},
		{
			name: "GraphQL answer without the connection",
			prepare: func(w world) {
				w.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, "POST /graphql") {
						return nil
					}
					return &response{status: http.StatusOK, body: `{"data":{"repository":{}}}`}
				}
			},
		},
		{
			name: "GraphQL next page without cursor",
			prepare: func(w world) {
				w.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, "POST /graphql") {
						return nil
					}
					page := `{"pageInfo":{"hasNextPage":true},"nodes":[]}`
					return &response{status: http.StatusOK, body: `{"data":{"repository":{"refs":` + page + `,"pullRequests":` + page + `}}}`}
				}
			},
		},
		{
			name:    "repository file is a directory",
			prepare: func(w world) { w.fork.fileTypes["bookkeeper.yaml"] = "dir" },
		},
		{
			name:    "repository file is a submodule",
			prepare: func(w world) { w.fork.fileTypes["bookkeeper.yaml"] = "submodule" },
		},
		{
			name:    "upstream repository file is too large to read",
			prepare: func(w world) { w.upstream.fileTypes[".bookkeeper.yaml"] = "large" },
		},
		{
			name:    "fork with no upstream",
			prepare: func(w world) { w.fork.repository.Parent = nil },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			w := forkWorld(t)
			connected := w.connect(&sleeps{})
			test.prepare(w)

			got, err := connected.Inspect(context.Background(), listed(w.fork))

			if err == nil || !reflect.DeepEqual(got, forge.Snapshot{}) {
				t.Errorf("Inspect() = %+v, %v; want an empty snapshot and an error", got, err)
			}
		})
	}
}

func TestInspectRefusesADifferentRepository(t *testing.T) {
	w := forkWorld(t)
	connected := w.connect(&sleeps{})
	tests := []forge.Repository{
		{ID: "3", Owner: "alice", Name: "tool"},
		{Owner: "alice", Name: "tool"},
		{ID: "9", Owner: "bob", Name: "tool"},
	}
	for _, repository := range tests {
		if _, err := connected.Inspect(context.Background(), repository); err == nil {
			t.Errorf("Inspect(%+v) succeeded", repository)
		}
	}
}

func TestInspectEmptyRepository(t *testing.T) {
	fake := newFakeGitHub(t)
	repository := newRepository(1, "alice/empty")
	repository.repository.ForksCount = new(1)
	fake.add(repository)
	connected := fake.connect(&sleeps{})

	got, err := connected.Inspect(context.Background(), listed(repository))
	if err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	if len(got.Branches) != 0 || len(got.Files) != 0 || got.OpenPullRequests != 0 || len(got.IssueAndPullRequestEvents) != 0 {
		t.Errorf("Inspect() = %+v, want nothing in an empty repository", got)
	}
	if got := fake.count("GET /repos/alice/empty/contents/") + fake.count("POST /graphql"); got != 0 {
		t.Errorf("unnecessary calls: %v", fake.calls())
	}
}

func standalone(t *testing.T) (*fakeGitHub, *fakeRepository) {
	t.Helper()
	fake := newFakeGitHub(t)
	repository := newRepository(1, "alice/project")
	repository.branch("main", "sha-main", "identical", user("alice"), 10)
	repository.branch("topic", "sha-topic", "ahead", user("alice"), 11)
	fake.add(repository)
	return fake, repository
}

func inspectTopic(t *testing.T, fake *fakeGitHub, repository *fakeRepository) (forge.Branch, error) {
	t.Helper()
	connected := fake.connect(&sleeps{})
	snapshot, err := connected.Inspect(context.Background(), listed(repository))
	if err != nil {
		return forge.Branch{}, err
	}
	return branchNamed(t, snapshot, "topic"), nil
}

func TestInspectMergeStatus(t *testing.T) {
	contained := forge.MergeStatus{ContainedInDefault: true}
	viaPullRequest := forge.MergeStatus{HeadOfPullRequestMergedIntoDefault: true}
	tests := []struct {
		name    string
		prepare func(*fakeRepository)
		want    forge.MergeStatus
	}{
		{name: "ahead of the default branch", prepare: func(*fakeRepository) {}},
		{name: "diverged", prepare: func(r *fakeRepository) { r.compare["sha-topic"] = "diverged" }},
		{name: "behind", prepare: func(r *fakeRepository) { r.compare["sha-topic"] = "behind" }, want: contained},
		{name: "identical", prepare: func(r *fakeRepository) { r.compare["sha-topic"] = "identical" }, want: contained},
		{
			name: "head of a pull request merged into the default branch",
			prepare: func(r *fakeRepository) {
				r.pulls = []*gh.PullRequest{mergedPull(pull(1, r, "topic", "sha-topic", r, "main"))}
			},
			want: viaPullRequest,
		},
		{
			name: "same tip merged from another branch name",
			prepare: func(r *fakeRepository) {
				r.pulls = []*gh.PullRequest{mergedPull(pull(1, r, "other", "sha-topic", r, "main"))}
			},
			want: viaPullRequest,
		},
		{
			name: "merged only into a feature branch",
			prepare: func(r *fakeRepository) {
				r.pulls = []*gh.PullRequest{mergedPull(pull(1, r, "topic", "sha-topic", r, "develop"))}
			},
		},
		{
			name: "tip moved after the merge",
			prepare: func(r *fakeRepository) {
				r.pulls = []*gh.PullRequest{mergedPull(pull(1, r, "topic", "sha-older", r, "main"))}
			},
		},
		{
			name: "closed without merging",
			prepare: func(r *fakeRepository) {
				r.pulls = []*gh.PullRequest{closedPull(pull(1, r, "topic", "sha-topic", r, "main"))}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake, repository := standalone(t)
			test.prepare(repository)

			got, err := inspectTopic(t, fake, repository)
			if err != nil {
				t.Fatalf("Inspect(): %v", err)
			}

			if got.Merged != test.want {
				t.Errorf("merged = %+v, want %+v", got.Merged, test.want)
			}
			if got.HeadAuthor != (forge.Actor{Login: "alice"}) || !got.HeadAuthoredAt.Equal(day(11)) {
				t.Errorf("head = %+v at %v", got.HeadAuthor, got.HeadAuthoredAt)
			}
		})
	}
}

func TestInspectFetchesTheTipWhenTheComparisonOmitsIt(t *testing.T) {
	fake, repository := standalone(t)
	fake.intercept = func(key string, _ *http.Request) *response {
		if !strings.Contains(key, "/compare/sha-main...sha-topic") {
			return nil
		}
		return &response{status: http.StatusOK, body: `{"status":"ahead","commits":[{"sha":"sha-other"}]}`}
	}

	got, err := inspectTopic(t, fake, repository)
	if err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	if !got.HeadAuthoredAt.Equal(day(11)) || got.Merged.ContainedInDefault {
		t.Errorf("branch = %+v", got)
	}
	if fake.count("GET /repos/alice/project/commits/sha-topic") != 1 {
		t.Errorf("calls = %v", fake.calls())
	}
}

func TestInspectOrphanBranch(t *testing.T) {
	fake, repository := standalone(t)
	repository.orphans["sha-topic"] = true
	repository.pulls = []*gh.PullRequest{mergedPull(pull(1, repository, "topic", "sha-topic", repository, "main"))}

	got, err := inspectTopic(t, fake, repository)
	if err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	want := forge.MergeStatus{HeadOfPullRequestMergedIntoDefault: true}
	if got.Merged != want || got.HeadAuthor != (forge.Actor{Login: "alice"}) || !got.HeadAuthoredAt.Equal(day(11)) {
		t.Errorf("branch = %+v, want merged %+v with its head commit", got, want)
	}
}

func TestInspectOrphanBranchOnlyForThatExactAnswer(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		message string
	}{
		{name: "other 404", status: http.StatusNotFound, message: "Not Found"},
		{name: "message not at the start", status: http.StatusNotFound, message: "Error: No common ancestor between a and b."},
		{name: "different wording", status: http.StatusNotFound, message: "No common ancestor."},
		{name: "other status", status: http.StatusForbidden, message: "No common ancestor between a and b."},
		{name: "server error", status: http.StatusInternalServerError, message: "No common ancestor between a and b."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake, repository := standalone(t)
			fake.intercept = failing("GET /repos/alice/project/compare/sha-main...sha-topic", test.status, test.message)

			if _, err := inspectTopic(t, fake, repository); err == nil {
				t.Error("Inspect() succeeded")
			}
		})
	}
}

func TestInspectAttributesEventsToWhoActed(t *testing.T) {
	fake, repository := standalone(t)
	event := func(kind, actor string, at int) *gh.IssueEvent {
		return &gh.IssueEvent{Event: &kind, Actor: user(actor), CreatedAt: stamp(at)}
	}
	assigned := event("assigned", "assignee-one", 20)
	assigned.Assigner = user("assigner")
	unassigned := event("unassigned", "assignee-two", 21)
	unassigned.Assigner = botUser("triage[bot]")
	requested := event("review_requested", "reviewer-one", 22)
	requested.ReviewRequester = user("requester")
	removed := event("review_request_removed", "reviewer-two", 23)
	removed.ReviewRequester = user("remover")
	closed := event("closed", "closer", 24)
	closed.Assigner = user("not-the-closer")
	closed.ReviewRequester = user("not-the-closer")
	repository.issueEvents = []*gh.IssueEvent{
		assigned, unassigned, requested, removed, closed,
		event("assigned", "unnamed-assigner", 19),
		event("review_requested", "unnamed-requester", 18),
	}
	connected := fake.connect(&sleeps{})

	snapshot, err := connected.Inspect(context.Background(), listed(repository))
	if err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	at := func(login string, bot bool, n int) forge.Event {
		return forge.Event{Actor: forge.Actor{Login: login, IsBot: bot}, At: day(n)}
	}
	want := []forge.Event{
		at("closer", false, 24),
		at("remover", false, 23),
		at("requester", false, 22),
		at("triage[bot]", true, 21),
		at("assigner", false, 20),
		at("unnamed-assigner", false, 19),
		at("unnamed-requester", false, 18),
	}
	if !reflect.DeepEqual(snapshot.IssueAndPullRequestEvents, want) {
		t.Errorf("events = %+v, want %+v", snapshot.IssueAndPullRequestEvents, want)
	}
}

func TestInspectReadsNoRulesForTheDefaultBranch(t *testing.T) {
	fake, repository := standalone(t)

	if _, err := inspectTopic(t, fake, repository); err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	if fake.count("GET /repos/alice/project/rules/branches/main") != 0 ||
		fake.count("GET /repos/alice/project/rules/branches/topic") != 1 {
		t.Errorf("calls = %v, want rules of topic only", fake.calls())
	}
}

const upgradeMessage = "Upgrade to GitHub Pro or make this repository public to enable this feature."

func TestInspectProtection(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*fakeRepository)
		want    bool
	}{
		{name: "unprotected", prepare: func(*fakeRepository) {}},
		{name: "classic protection", prepare: func(r *fakeRepository) { r.branches[1].Protected = new(true) }, want: true},
		{name: "deletion rule", prepare: func(r *fakeRepository) { r.rules["topic"] = []string{"deletion"} }, want: true},
		{
			name:    "deletion rule on a later page",
			prepare: func(r *fakeRepository) { r.rules["topic"] = []string{"creation", "update", "deletion"} },
			want:    true,
		},
		{name: "rules that allow deletion", prepare: func(r *fakeRepository) { r.rules["topic"] = []string{"creation", "non_fast_forward"} }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake, repository := standalone(t)
			fake.pageSize = 1
			test.prepare(repository)

			got, err := inspectTopic(t, fake, repository)
			if err != nil {
				t.Fatalf("Inspect(): %v", err)
			}

			if got.Protected != test.want {
				t.Errorf("protected = %t, want %t", got.Protected, test.want)
			}
		})
	}
}

func rulesAnswer(status int, message string) func(string, *http.Request) *response {
	return func(key string, _ *http.Request) *response {
		if !strings.Contains(key, "/rules/branches/") {
			return nil
		}
		return errorResponse(status, message)
	}
}

func TestInspectWithoutRulesetsOnThePlan(t *testing.T) {
	for _, visibility := range []string{"private", "internal"} {
		fake, repository := standalone(t)
		repository.repository.Visibility = new(visibility)
		repository.branch("classic", "sha-classic", "behind", user("alice"), 12)
		repository.branches[2].Protected = new(true)
		fake.intercept = rulesAnswer(http.StatusForbidden, upgradeMessage)
		connected := fake.connect(&sleeps{})

		snapshot, err := connected.Inspect(context.Background(), listed(repository))
		if err != nil {
			t.Fatalf("%s: Inspect(): %v", visibility, err)
		}

		if branchNamed(t, snapshot, "topic").Protected || !branchNamed(t, snapshot, "classic").Protected {
			t.Errorf("%s: branches = %+v, want only classic protection", visibility, snapshot.Branches)
		}
		if got := fake.count("GET /repos/alice/project/rules/"); got != 1 {
			t.Errorf("%s: rules requests = %d, want 1", visibility, got)
		}
	}
}

func TestInspectWithoutRulesetsOnlyForThatExactAnswer(t *testing.T) {
	tests := []struct {
		name       string
		visibility string
		status     int
		message    string
	}{
		{name: "public repository", visibility: "public", status: http.StatusForbidden, message: upgradeMessage},
		{name: "other 403", visibility: "private", status: http.StatusForbidden, message: "Resource not accessible by integration"},
		{name: "similar 403", visibility: "private", status: http.StatusForbidden, message: "Upgrade to GitHub Pro to enable this feature."},
		{name: "404", visibility: "private", status: http.StatusNotFound, message: upgradeMessage},
		{name: "server error", visibility: "private", status: http.StatusInternalServerError, message: upgradeMessage},
		{name: "unauthorized", visibility: "private", status: http.StatusUnauthorized, message: upgradeMessage},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake, repository := standalone(t)
			repository.repository.Visibility = new(test.visibility)
			fake.intercept = rulesAnswer(test.status, test.message)

			if _, err := inspectTopic(t, fake, repository); err == nil {
				t.Error("Inspect() succeeded")
			}
		})
	}
}

func TestInspectFindsOpenPullRequestsInOtherRepositoriesOfTheNetwork(t *testing.T) {
	fake, repository := standalone(t)
	repository.repository.ForksCount = new(2)
	repository.crossPulls = []crossPull{{branch: "topic", base: "carol/project", number: 4}}

	connected := fake.connect(&sleeps{})
	snapshot, err := connected.Inspect(context.Background(), listed(repository))
	if err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	if !branchNamed(t, snapshot, "topic").OpenPullRequestHead || snapshot.OpenPullRequests != 1 {
		t.Errorf("snapshot = %+v, want topic to head one open pull request", snapshot)
	}
}

func TestInspectStandaloneRepositoryNeedsNoGraphQLWithoutPullRequests(t *testing.T) {
	fake, repository := standalone(t)

	if _, err := inspectTopic(t, fake, repository); err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	if got := fake.count("POST /graphql"); got != 0 {
		t.Errorf("GraphQL calls = %d, want 0", got)
	}
}

func TestInspectDeletedHeadRepository(t *testing.T) {
	fake, repository := standalone(t)
	deleted := pull(1, repository, "topic", "sha-x", repository, "main")
	deleted.Head.Repo = nil
	repository.pulls = []*gh.PullRequest{deleted}
	connected := fake.connect(&sleeps{})

	snapshot, err := connected.Inspect(context.Background(), listed(repository))
	if err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	if branchNamed(t, snapshot, "topic").OpenPullRequestHead || snapshot.OpenPullRequests != 1 {
		t.Errorf("snapshot = %+v, want one incoming pull request and no head", snapshot)
	}
	if !branchNamed(t, snapshot, "main").OpenPullRequestBase {
		t.Error("main is not the base of the open pull request")
	}
}
