package github_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/github"
)

func TestNewMatchesTheInstallationByAccountLogin(t *testing.T) {
	fake := newFakeGitHub(t)
	fake.pageSize = 1
	fake.installations = []*gh.Installation{
		{ID: new(int64(5)), Account: user("someone-else")},
		{ID: new(int64(7)), Account: user("Alice")},
	}
	account := config.Account{Name: "alice", AppID: 1, PrivateKeyFile: privateKeyFile(t)}

	if _, err := github.New(context.Background(), account, fake.options(&sleeps{})); err != nil {
		t.Fatalf("New(): %v", err)
	}
	if got := fake.count("POST /app/installations/7/access_tokens"); got != 1 {
		t.Errorf("token requests for installation 7 = %d, want 1; calls %v", got, fake.calls())
	}
}

func TestNewFailures(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*fakeGitHub, *config.Account)
		want    string
	}{
		{
			name:    "no installation for the account",
			prepare: func(f *fakeGitHub, _ *config.Account) { f.installations[0].Account = user("alice-2") },
			want:    "no installation",
		},
		{
			name:    "suspended installation",
			prepare: func(f *fakeGitHub, _ *config.Account) { f.installations[0].SuspendedAt = stamp(1) },
			want:    "suspended",
		},
		{
			name: "installations cannot be listed",
			prepare: func(f *fakeGitHub, _ *config.Account) {
				f.intercept = func(string, *http.Request) *response { return &response{status: http.StatusUnauthorized} }
			},
			want: "list installations",
		},
		{
			name: "installation token is refused",
			prepare: func(f *fakeGitHub, _ *config.Account) {
				f.intercept = failing("POST /app/installations/7/access_tokens", http.StatusForbidden, "Forbidden")
			},
			want: "authenticate installation",
		},
		{
			name:    "missing private key",
			prepare: func(_ *fakeGitHub, a *config.Account) { a.PrivateKeyFile = "/does/not/exist.pem" },
			want:    "private key",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeGitHub(t)
			account := config.Account{Name: "alice", AppID: 1, PrivateKeyFile: privateKeyFile(t)}
			test.prepare(fake, &account)

			connected, err := github.New(context.Background(), account, fake.options(&sleeps{}))

			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("New() error = %v, want it to mention %q", err, test.want)
			}
			if connected != nil {
				t.Errorf("New() = %v, want nil", connected)
			}
		})
	}
}

func TestMutationsAreNotSupportedAndMakeNoRequests(t *testing.T) {
	fake := newFakeGitHub(t)
	connected := fake.connect(&sleeps{})
	ctx := context.Background()
	repository := forge.Repository{ID: "1", Owner: "alice", Name: "project"}

	if got := connected.Capabilities(); got != (forge.Capabilities{}) {
		t.Errorf("Capabilities() = %+v, want none", got)
	}
	failures := []error{
		connected.DeleteBranch(ctx, repository, forge.Branch{Name: "topic", Tip: "abc"}),
		connected.ArchiveRepository(ctx, repository),
		connected.DeleteRepository(ctx, repository),
	}
	for _, err := range failures {
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("error = %v, want %v", err, errors.ErrUnsupported)
		}
	}
	if calls := fake.calls(); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
}

func TestRepositories(t *testing.T) {
	fake := newFakeGitHub(t)
	fake.pageSize = 1
	own := newRepository(1, "alice/project")
	own.repository.Topics = []string{"go", "cli"}
	own.repository.Visibility = new("private")
	own.repository.Archived = new(true)
	upstream := newRepository(9, "bob/tool")
	upstream.repository.DefaultBranch = new("trunk")
	fork := newRepository(2, "alice/tool").forkOf(upstream)
	fake.add(own, fork, upstream)
	connected := fake.connect(&sleeps{})

	got, err := connected.Repositories(context.Background())
	if err != nil {
		t.Fatalf("Repositories(): %v", err)
	}

	want := []forge.Repository{
		{
			ID: "1", Owner: "alice", Name: "project", Visibility: forge.VisibilityPrivate, Archived: true,
			DefaultBranch: "main", Topics: []string{"go", "cli"}, CreatedAt: day(1),
			Creator: &forge.Actor{Login: "alice"},
		},
		{
			ID: "2", Owner: "alice", Name: "tool", Visibility: forge.VisibilityPublic, Fork: true,
			DefaultBranch: "main", CreatedAt: day(1),
			Creator: &forge.Actor{Login: "alice"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Repositories() = %+v, want %+v", got, want)
	}
	if calls := fake.calls(); fake.count("GET /installation/repositories?") != len(calls) {
		t.Errorf("calls = %v, want only the listing", calls)
	}
}

func TestUnreadableForkFailsOnlyItsInspect(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*fakeGitHub, *fakeRepository)
	}{
		{
			name: "fork detail fails",
			prepare: func(f *fakeGitHub, _ *fakeRepository) {
				f.intercept = failing("GET /repos/alice/tool", http.StatusNotFound, "Not Found")
			},
		},
		{
			name:    "fork without upstream",
			prepare: func(_ *fakeGitHub, fork *fakeRepository) { fork.repository.Parent = nil },
		},
		{
			name: "upstream cannot be read",
			prepare: func(f *fakeGitHub, _ *fakeRepository) {
				f.intercept = failing("GET /repos/bob/tool", http.StatusForbidden, "Forbidden")
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeGitHub(t)
			own := newRepository(1, "alice/project")
			upstream := newRepository(9, "bob/tool")
			fork := newRepository(2, "alice/tool").forkOf(upstream)
			fake.add(own, fork, upstream)
			connected := fake.connect(&sleeps{})
			test.prepare(fake, fork)

			repositories, err := connected.Repositories(context.Background())
			if err != nil || len(repositories) != 2 {
				t.Fatalf("Repositories() = %+v, %v; want both repositories", repositories, err)
			}

			if _, err := connected.Inspect(context.Background(), repositories[0]); err != nil {
				t.Errorf("Inspect(%s): %v", repositories[0].Name, err)
			}
			got, err := connected.Inspect(context.Background(), repositories[1])
			if err == nil || !reflect.DeepEqual(got, forge.Snapshot{}) {
				t.Errorf("Inspect(%s) = %+v, %v; want an empty snapshot and an error", repositories[1].Name, got, err)
			}
		})
	}
}

func TestRepositoriesOwnedByAnOrganizationHaveNoCreator(t *testing.T) {
	fake := newFakeGitHub(t)
	repository := newRepository(1, "alice/project")
	repository.repository.Owner.Type = new("Organization")
	fake.add(repository)
	connected := fake.connect(&sleeps{})

	got, err := connected.Repositories(context.Background())
	if err != nil {
		t.Fatalf("Repositories(): %v", err)
	}

	if len(got) != 1 || got[0].Creator != nil {
		t.Errorf("Repositories() = %+v, want one repository without creator", got)
	}
}

func TestRepositoriesFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*fakeGitHub)
	}{
		{
			name:    "listing is shorter than the total",
			prepare: func(f *fakeGitHub) { f.totalCount = new(3) },
		},
		{
			name: "second page fails",
			prepare: func(f *fakeGitHub) {
				f.intercept = failing("GET /installation/repositories?page=2", http.StatusNotFound, "Not Found")
			},
		},
		{
			name:    "unknown visibility",
			prepare: func(f *fakeGitHub) { f.repositories[0].repository.Visibility = nil },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeGitHub(t)
			fake.pageSize = 1
			fake.add(newRepository(1, "alice/project"), newRepository(2, "alice/tool").forkOf(newRepository(9, "bob/tool")))
			connected := fake.connect(&sleeps{})
			test.prepare(fake)

			got, err := connected.Repositories(context.Background())

			if err == nil || got != nil {
				t.Errorf("Repositories() = %+v, %v; want nil and an error", got, err)
			}
		})
	}
}

func failing(prefix string, status int, message string) func(string, *http.Request) *response {
	return func(key string, _ *http.Request) *response {
		if key != prefix && !strings.HasPrefix(key, prefix+"&") && !strings.HasPrefix(key, prefix+"?per_page=") {
			return nil
		}
		return errorResponse(status, message)
	}
}

func errorResponse(status int, message string) *response {
	return &response{status: status, body: `{"message":"` + message + `"}`}
}

func branchNamed(t *testing.T, snapshot forge.Snapshot, name string) forge.Branch {
	t.Helper()
	index := slices.IndexFunc(snapshot.Branches, func(b forge.Branch) bool { return b.Name == name })
	if index < 0 {
		t.Fatalf("no branch %q in %+v", name, snapshot.Branches)
	}
	return snapshot.Branches[index]
}
