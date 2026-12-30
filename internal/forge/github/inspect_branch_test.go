package github_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

func fixtures() map[string]func(*testing.T) (*fakeGitHub, *fakeRepository) {
	adjusted := func(adjust func(*fakeGitHub, *fakeRepository)) func(*testing.T) (*fakeGitHub, *fakeRepository) {
		return func(t *testing.T) (*fakeGitHub, *fakeRepository) {
			t.Helper()
			fake, repository := standalone(t)
			adjust(fake, repository)
			return fake, repository
		}
	}
	return map[string]func(*testing.T) (*fakeGitHub, *fakeRepository){
		"fork": func(t *testing.T) (*fakeGitHub, *fakeRepository) {
			t.Helper()
			w := forkWorld(t)
			return w.fakeGitHub, w.fork
		},
		"upstream of the fork": func(t *testing.T) (*fakeGitHub, *fakeRepository) {
			t.Helper()
			w := forkWorld(t)
			w.upstream.repository.Owner = user("alice")
			w.upstream.repository.FullName = new("alice/upstream")
			w.upstream.repository.Name = new("upstream")
			w.fork.repository.Parent = w.upstream.repository
			w.upstream.branch("trunk", "sha-trunk", "identical", user("alice"), 3)
			w.upstream.repository.ForksCount = new(2)
			return w.fakeGitHub, w.upstream
		},
		"standalone": adjusted(func(*fakeGitHub, *fakeRepository) {}),
		"merged and protected": adjusted(func(_ *fakeGitHub, r *fakeRepository) {
			r.branch("classic", "sha-classic", "diverged", user("alice"), 12)
			r.branches[2].Protected = new(true)
			r.branch("twin", "sha-topic", "ahead", user("alice"), 11)
			r.pulls = []*gh.PullRequest{mergedPull(pull(1, r, "other", "sha-topic", r, "main"))}
			r.rules["topic"] = []string{"deletion"}
		}),
		"orphan and cross pull request": adjusted(func(_ *fakeGitHub, r *fakeRepository) {
			r.orphans["sha-topic"] = true
			r.repository.ForksCount = new(2)
			r.crossPulls = []crossPull{{branch: "topic", base: "carol/project", number: 4}}
			r.activityBy("push", "topic", user("alice"), 30)
			r.activityBy("branch_creation", "topic", user("alice"), 5)
			r.activityBy("push", "topic-2", user("alice"), 40)
		}),
		"private without rulesets": adjusted(func(f *fakeGitHub, r *fakeRepository) {
			r.repository.Visibility = new("private")
			r.files["bookkeeper.yaml"] = "ignore: false\n"
			f.intercept = rulesAnswer(http.StatusForbidden, upgradeMessage)
		}),
	}
}

func TestInspectBranchAgreesWithInspect(t *testing.T) {
	for name, fixture := range fixtures() {
		t.Run(name, func(t *testing.T) {
			for _, pageSize := range []int{100, 2, 1} {
				fake, repository := fixture(t)
				fake.pageSize = pageSize
				connected := fake.connect(&sleeps{})
				full, err := connected.Inspect(context.Background(), listed(repository))
				if err != nil {
					t.Fatalf("Inspect(): %v", err)
				}
				if len(full.Branches) == 0 {
					t.Fatal("fixture has no branches")
				}

				for _, branch := range full.Branches {
					got, err := connected.InspectBranch(context.Background(), listed(repository), branch.Name)
					if err != nil {
						t.Fatalf("InspectBranch(%s): %v", branch.Name, err)
					}
					want := forge.Snapshot{
						Repository:    full.Repository,
						Branches:      []forge.Branch{branch},
						Files:         full.Files,
						UpstreamFiles: full.UpstreamFiles,
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("page size %d: InspectBranch(%s) = %+v, want %+v", pageSize, branch.Name, got, want)
					}
				}
			}
		})
	}
}

func TestInspectBranchReadsNothingAboutOtherBranches(t *testing.T) {
	w := forkWorld(t)
	connected := w.connect(&sleeps{})

	if _, err := connected.InspectBranch(context.Background(), listed(w.fork), "feature/open"); err != nil {
		t.Fatalf("InspectBranch(): %v", err)
	}

	for _, call := range w.calls() {
		for _, unwanted := range []string{"/issues", "/comments", "/reviews", "pullRequests(", "refs("} {
			if strings.Contains(call, unwanted) {
				t.Errorf("unwanted request %s", call)
			}
		}
	}
	if got := w.count("GET /repos/alice/tool/compare/"); got != 1 {
		t.Errorf("comparisons = %d, want 1", got)
	}
	if got := w.count("GET /repos/bob/tool/pulls?"); got != 1 {
		t.Errorf("upstream pull request lists = %d, want 1", got)
	}
}

func TestInspectBranchOfAMissingBranch(t *testing.T) {
	w := forkWorld(t)
	connected := w.connect(&sleeps{})

	for _, name := range []string{"gone", "feature", "Main"} {
		got, err := connected.InspectBranch(context.Background(), listed(w.fork), name)
		if err != nil {
			t.Fatalf("InspectBranch(%s): %v", name, err)
		}
		if len(got.Branches) != 0 || got.Repository.ID != "2" || len(got.Files) != 1 || len(got.UpstreamFiles) != 1 {
			t.Errorf("InspectBranch(%s) = %+v, want the repository without branches", name, got)
		}
	}
}

func TestInspectBranchRefusesADifferentRepository(t *testing.T) {
	w := forkWorld(t)
	connected := w.connect(&sleeps{})

	got, err := connected.InspectBranch(context.Background(), forge.Repository{ID: "3", Owner: "alice", Name: "tool"}, "main")

	if err == nil || !reflect.DeepEqual(got, forge.Snapshot{}) {
		t.Errorf("InspectBranch() = %+v, %v; want an error", got, err)
	}
}

func TestInspectBranchFailsClosedWhenAnyRequestFails(t *testing.T) {
	w := forkWorld(t)
	connected := w.connect(&sleeps{})
	if _, err := connected.InspectBranch(context.Background(), listed(w.fork), "to-upstream"); err != nil {
		t.Fatalf("InspectBranch(): %v", err)
	}
	requests := w.calls()
	for _, path := range []string{
		"GET /repos/bob/tool", "/branches", "/activity?", "/pulls?", "head=alice", "/compare/", "/rules/branches/",
		"/contents/", "ref(",
	} {
		if !slices.ContainsFunc(requests, func(request string) bool { return strings.Contains(request, path) }) {
			t.Errorf("no request contains %q in %v", path, requests)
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

			got, err := connected.InspectBranch(context.Background(), listed(w.fork), "to-upstream")

			if err == nil || !reflect.DeepEqual(got, forge.Snapshot{}) {
				t.Errorf("%d from %s: InspectBranch() = %+v, %v; want an error", status, target, got, err)
			}
		}
	}
}

func TestInspectBranchFailsClosedWithoutTheRefInGraphQL(t *testing.T) {
	w := forkWorld(t)
	connected := w.connect(&sleeps{})
	w.intercept = func(key string, _ *http.Request) *response {
		if !strings.HasPrefix(key, "POST /graphql") {
			return nil
		}
		return &response{status: http.StatusOK, body: `{"data":{"repository":{"ref":null}}}`}
	}

	if _, err := connected.InspectBranch(context.Background(), listed(w.fork), "contained"); err == nil {
		t.Error("InspectBranch() succeeded")
	}
}
