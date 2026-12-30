package github_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/github"
)

var writeEverything = map[string]string{
	"metadata": "read", "contents": "write", "pull_requests": "read", "issues": "read", "administration": "write",
}

func grant(contents, pullRequests, issues, administration string) map[string]string {
	permissions := map[string]string{"metadata": "read"}
	for name, level := range map[string]string{
		"contents": contents, "pull_requests": pullRequests, "issues": issues, "administration": administration,
	} {
		if level != "" {
			permissions[name] = level
		}
	}
	return permissions
}

func mutable(t *testing.T) (*fakeGitHub, *fakeRepository, *github.Forge, *sleeps) {
	t.Helper()
	fake := newFakeGitHub(t)
	fake.permissions = writeEverything
	repository := newRepository(1, "alice/project")
	repository.branch("main", "sha-main", "identical", user("alice"), 10)
	repository.branch("feature/old", "sha-old", "behind", user("alice"), 11)
	fake.add(repository)
	sleeper := &sleeps{}
	return fake, repository, fake.connect(sleeper), sleeper
}

func oldBranch() forge.Branch {
	return forge.Branch{Name: "feature/old", Tip: "sha-old"}
}

func expectWrites(t *testing.T, fake *fakeGitHub, want ...string) {
	t.Helper()
	if got := fake.written(); !slices.Equal(got, want) {
		t.Errorf("writes = %q, want %q", got, want)
	}
}

func branchList(repository *fakeRepository) []string {
	var names []string
	for _, branch := range repository.branches {
		names = append(names, branch.GetName())
	}
	return names
}

func mutations(connected *github.Forge, repository forge.Repository) map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		"delete branch": func(ctx context.Context) error { return connected.DeleteBranch(ctx, repository, oldBranch()) },
		"archive":       func(ctx context.Context) error { return connected.ArchiveRepository(ctx, repository) },
		"delete":        func(ctx context.Context) error { return connected.DeleteRepository(ctx, repository) },
	}
}

func TestCapabilitiesFollowTheGrantedPermissions(t *testing.T) {
	tests := []struct {
		name        string
		permissions map[string]string
		want        forge.Capabilities
	}{
		{name: "none"},
		{name: "read only", permissions: grant("read", "read", "read", "read")},
		{name: "other writes", permissions: grant("read", "write", "write", "")},
		{name: "contents", permissions: grant("write", "read", "read", ""), want: forge.Capabilities{DeleteBranch: true}},
		{
			name:        "administration",
			permissions: grant("read", "read", "read", "write"),
			want:        forge.Capabilities{ArchiveRepository: true, DeleteRepository: true},
		},
		{name: "no contents", permissions: grant("", "read", "read", "write")},
		{name: "no pull requests", permissions: grant("write", "", "read", "write")},
		{name: "no issues", permissions: grant("write", "read", "", "write")},
		{
			name:        "both",
			permissions: writeEverything,
			want:        forge.Capabilities{DeleteBranch: true, ArchiveRepository: true, DeleteRepository: true},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeGitHub(t)
			fake.permissions = test.permissions
			repository := newRepository(1, "alice/project")
			fake.add(repository)
			connected := fake.connect(&sleeps{})

			if got := connected.Capabilities(); got != test.want {
				t.Errorf("Capabilities() = %+v, want %+v", got, test.want)
			}
			supported := map[string]bool{
				"delete branch": test.want.DeleteBranch,
				"archive":       test.want.ArchiveRepository,
				"delete":        test.want.DeleteRepository,
			}
			for name, mutate := range mutations(connected, listed(repository)) {
				if supported[name] {
					continue
				}
				if err := mutate(context.Background()); !errors.Is(err, errors.ErrUnsupported) {
					t.Errorf("%s error = %v, want %v", name, err, errors.ErrUnsupported)
				}
			}
			if calls := fake.calls(); len(calls) != 0 {
				t.Errorf("calls = %v, want none", calls)
			}
		})
	}
}

func TestDeleteBranchComparesAndSwapsTheTip(t *testing.T) {
	fake, repository, connected, _ := mutable(t)

	if err := connected.DeleteBranch(context.Background(), listed(repository), oldBranch()); err != nil {
		t.Fatalf("DeleteBranch(): %v", err)
	}

	expectWrites(t, fake, "updateRefs R_1 refs/heads/feature/old sha-old "+zeroOID)
	if got := branchList(repository); !slices.Equal(got, []string{"main"}) {
		t.Errorf("branches = %v", got)
	}
	if calls := fake.calls(); len(calls) != 2 || calls[0] != "GET /repos/alice/project" {
		t.Errorf("calls = %v, want the repository and then the mutation", calls)
	}
}

func TestDeleteBranchFailures(t *testing.T) {
	tests := []struct {
		name      string
		branch    forge.Branch
		prepare   func(*fakeGitHub, *fakeRepository)
		tipMoved  bool
		mentions  string
		wantsRead bool
	}{
		{
			name:     "moved tip",
			branch:   forge.Branch{Name: "feature/old", Tip: "sha-evaluated"},
			tipMoved: true, wantsRead: true,
		},
		{
			name:     "missing branch",
			branch:   forge.Branch{Name: "gone", Tip: "sha-old"},
			mentions: genericGraphQLError, wantsRead: true,
		},
		{
			name:     "protected branch",
			branch:   oldBranch(),
			prepare:  func(_ *fakeGitHub, r *fakeRepository) { r.branches[1].Protected = new(true) },
			mentions: "Cannot delete a protected branch", wantsRead: true,
		},
		{
			name:   "moved tip that cannot be read again",
			branch: forge.Branch{Name: "feature/old", Tip: "sha-evaluated"},
			prepare: func(f *fakeGitHub, _ *fakeRepository) {
				f.intercept = failing("GET /repos/alice/project/git/ref/heads/feature/old", http.StatusForbidden, "Forbidden")
			},
			mentions: genericGraphQLError, wantsRead: true,
		},
		{
			name:   "ref answer for another branch",
			branch: forge.Branch{Name: "feature/old", Tip: "sha-evaluated"},
			prepare: func(f *fakeGitHub, _ *fakeRepository) {
				f.intercept = func(key string, _ *http.Request) *response {
					if !strings.Contains(key, "/git/ref/") {
						return nil
					}
					return &response{status: http.StatusOK, body: `{"ref":"refs/heads/other","object":{"sha":"sha-other"}}`}
				}
			},
			mentions: genericGraphQLError, wantsRead: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake, repository, connected, _ := mutable(t)
			if test.prepare != nil {
				test.prepare(fake, repository)
			}

			err := connected.DeleteBranch(context.Background(), listed(repository), test.branch)

			if err == nil || errors.Is(err, forge.ErrTipMoved) != test.tipMoved || !strings.Contains(err.Error(), test.mentions) {
				t.Errorf("DeleteBranch() error = %v, want tip moved %t mentioning %q", err, test.tipMoved, test.mentions)
			}
			if len(fake.written()) != 1 {
				t.Errorf("writes = %q, want one attempt", fake.written())
			}
			if got := fake.count("GET /repos/alice/project/git/ref/") == 1; got != test.wantsRead {
				t.Errorf("calls = %v, want the ref read again", fake.calls())
			}
			if got := branchList(repository); !slices.Equal(got, []string{"main", "feature/old"}) {
				t.Errorf("branches = %v", got)
			}
		})
	}
}

func TestDeleteBranchRefusesAnIncompleteBranch(t *testing.T) {
	fake, repository, connected, _ := mutable(t)

	for _, branch := range []forge.Branch{{Name: "feature/old"}, {Tip: "sha-old"}, {Name: "feature/old", Tip: zeroOID}} {
		if err := connected.DeleteBranch(context.Background(), listed(repository), branch); err == nil {
			t.Errorf("DeleteBranch(%+v) succeeded", branch)
		}
	}

	expectWrites(t, fake)
}

func TestMutationsRefuseAnythingButTheEvaluatedRepository(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*fakeGitHub, *fakeRepository, forge.Repository) forge.Repository
	}{
		{
			name: "renamed and a new repository has the old name",
			prepare: func(_ *fakeGitHub, r *fakeRepository, evaluated forge.Repository) forge.Repository {
				r.repository.ID = new(int64(2))
				r.repository.NodeID = new("R_2")
				return evaluated
			},
		},
		{
			name: "renamed and the old name redirects",
			prepare: func(f *fakeGitHub, r *fakeRepository, evaluated forge.Repository) forge.Repository {
				r.repository.Name = new("renamed")
				r.repository.FullName = new("alice/renamed")
				f.intercept = func(key string, _ *http.Request) *response {
					if key != "GET /repos/alice/project" {
						return nil
					}
					return &response{status: http.StatusMovedPermanently, header: map[string]string{"Location": "/repos/alice/renamed"}}
				}
				return evaluated
			},
		},
		{
			name: "transferred",
			prepare: func(_ *fakeGitHub, r *fakeRepository, evaluated forge.Repository) forge.Repository {
				r.repository.Owner = user("bob")
				return evaluated
			},
		},
		{
			name: "another account",
			prepare: func(_ *fakeGitHub, _ *fakeRepository, evaluated forge.Repository) forge.Repository {
				evaluated.Owner = "bob"
				return evaluated
			},
		},
		{
			name: "no ID",
			prepare: func(_ *fakeGitHub, _ *fakeRepository, evaluated forge.Repository) forge.Repository {
				evaluated.ID = ""
				return evaluated
			},
		},
		{
			name: "cannot be read again",
			prepare: func(f *fakeGitHub, _ *fakeRepository, evaluated forge.Repository) forge.Repository {
				f.intercept = failing("GET /repos/alice/project", http.StatusNotFound, "Not Found")
				return evaluated
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake, repository, connected, _ := mutable(t)
			evaluated := test.prepare(fake, repository, inspected(t, fake, connected, repository))

			for name, mutate := range mutations(connected, evaluated) {
				if err := mutate(context.Background()); err == nil {
					t.Errorf("%s succeeded", name)
				}
			}

			expectWrites(t, fake)
		})
	}
}

func TestArchiveRepository(t *testing.T) {
	fake, repository, connected, _ := mutable(t)

	if err := connected.ArchiveRepository(context.Background(), inspected(t, fake, connected, repository)); err != nil {
		t.Fatalf("ArchiveRepository(): %v", err)
	}

	expectWrites(t, fake, `PATCH /repos/alice/project {"archived":true}`)
	if !repository.repository.GetArchived() {
		t.Error("not archived")
	}
}

func TestArchiveRepositoryThatIsAlreadyArchived(t *testing.T) {
	tests := []struct {
		name   string
		second func(*fakeRepository) *response
		want   bool
	}{
		{name: "confirmed", want: true},
		{
			name: "not archived when read again",
			second: func(*fakeRepository) *response {
				return &response{status: http.StatusOK, body: `{"id":1,"name":"project","owner":{"login":"alice"},"archived":false}`}
			},
		},
		{
			name: "another repository when read again",
			second: func(*fakeRepository) *response {
				return &response{status: http.StatusOK, body: `{"id":2,"name":"project","owner":{"login":"alice"},"archived":true}`}
			},
		},
		{
			name:   "cannot be read again",
			second: func(*fakeRepository) *response { return errorResponse(http.StatusForbidden, "Forbidden") },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake, repository, connected, _ := mutable(t)
			repository.repository.Archived = new(true)
			evaluated := inspected(t, fake, connected, repository)
			reads := 0
			fake.intercept = func(key string, _ *http.Request) *response {
				if key != "GET /repos/alice/project" {
					return nil
				}
				if reads++; reads == 2 && test.second != nil {
					return test.second(repository)
				}
				return nil
			}

			err := connected.ArchiveRepository(context.Background(), evaluated)

			if (err == nil) != test.want {
				t.Errorf("ArchiveRepository() error = %v, want success %t", err, test.want)
			}
			if reads != 2 {
				t.Errorf("reads = %d, want 2", reads)
			}
		})
	}
}

func TestArchiveRepositoryReportsOtherAnswers(t *testing.T) {
	answers := map[string]*response{
		"another 403":             errorResponse(http.StatusForbidden, "Resource not accessible by integration"),
		"answer is not archived":  {status: http.StatusOK, body: `{"id":1,"archived":false}`},
		"answer is another":       {status: http.StatusOK, body: `{"id":2,"archived":true}`},
		"unexpected success code": {status: http.StatusAccepted, body: `{}`},
		"redirect": {
			status: http.StatusTemporaryRedirect,
			header: map[string]string{"Location": "/repos/alice/elsewhere"},
		},
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			fake, repository, connected, _ := mutable(t)
			evaluated := inspected(t, fake, connected, repository)
			fake.intercept = func(key string, _ *http.Request) *response {
				if key == "PATCH /repos/alice/project" {
					return answer
				}
				if strings.Contains(key, "elsewhere") {
					t.Errorf("redirect followed: %s", key)
				}
				return nil
			}

			if err := connected.ArchiveRepository(context.Background(), evaluated); err == nil {
				t.Error("ArchiveRepository() succeeded")
			}
		})
	}
}

func TestDeleteRepository(t *testing.T) {
	fake, repository, connected, _ := mutable(t)

	if err := connected.DeleteRepository(context.Background(), inspected(t, fake, connected, repository)); err != nil {
		t.Fatalf("DeleteRepository(): %v", err)
	}

	expectWrites(t, fake, "DELETE /repos/alice/project")
}

func TestMutationsAreNeverRetried(t *testing.T) {
	answers := map[string]*response{
		"500":              errorResponse(http.StatusInternalServerError, "Server Error"),
		"502":              errorResponse(http.StatusBadGateway, "Server Error"),
		"503":              errorResponse(http.StatusServiceUnavailable, "Server Error"),
		"rate limit":       {status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "1"}, body: `{}`},
		"connection lost":  {abort: true},
		"connection reset": {reset: true},
		"answer cut short": {status: http.StatusOK, body: `{"data":`, abort: true},
		"GraphQL rate limit": {
			status: http.StatusOK,
			header: map[string]string{"Retry-After": "1"},
			body:   `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`,
		},
	}
	writes := map[string]string{"delete branch": "POST /graphql", "archive": "PATCH ", "delete": "DELETE "}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			for operation, prefix := range writes {
				fake, repository, connected, sleeper := mutable(t)
				evaluated := inspected(t, fake, connected, repository)
				var attempts atomic.Int32
				fake.intercept = func(key string, _ *http.Request) *response {
					if !strings.HasPrefix(key, prefix) {
						return nil
					}
					attempts.Add(1)
					return answer
				}

				err := mutations(connected, evaluated)[operation](context.Background())

				if err == nil || attempts.Load() != 1 || len(sleeper.durations) != 0 {
					t.Errorf("%s: error %v, attempts %d, sleeps %v", operation, err, attempts.Load(), sleeper.durations)
				}
			}
		})
	}
}
