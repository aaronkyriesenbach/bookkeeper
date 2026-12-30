package github_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/github"
)

const installationToken = "installation-token"

var epoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func day(n int) time.Time {
	return epoch.Add(time.Duration(n) * 24 * time.Hour)
}

func stamp(n int) *gh.Timestamp {
	return &gh.Timestamp{Time: day(n)}
}

func user(login string) *gh.User {
	return &gh.User{Login: &login, Type: new("User")}
}

func botUser(login string) *gh.User {
	return &gh.User{Login: &login, Type: new("Bot")}
}

type response struct {
	status int
	header map[string]string
	body   string
	stall  bool
	abort  bool
	reset  bool
}

type crossPull struct {
	branch string
	base   string
	number int
}

type fakeRepository struct {
	repository           *gh.Repository
	branches             []*gh.Branch
	activity             []*gh.RepositoryActivity
	pulls                []*gh.PullRequest
	issues               []*gh.Issue
	issueComments        []*gh.IssueComment
	reviewComments       []*gh.PullRequestComment
	issueEvents          []*gh.IssueEvent
	reviews              map[int][]*gh.PullRequestReview
	threadEvents         map[int][]*gh.IssueEvent
	threadComments       map[int][]*gh.IssueComment
	threadReviewComments map[int][]*gh.PullRequestComment
	commits              map[string]*gh.RepositoryCommit
	compare              map[string]string
	orphans              map[string]bool
	rules                map[string][]string
	files                map[string]string
	fileTypes            map[string]string
	crossPulls           []crossPull
}

type fakeGitHub struct {
	t      *testing.T
	server *httptest.Server

	mu            sync.Mutex
	pageSize      int
	installations []*gh.Installation
	repositories  []*fakeRepository
	totalCount    *int
	requests      []string
	methods       []string
	intercept     func(key string, request *http.Request) *response
	release       chan struct{}
	permissions   map[string]string
	writes        []string

	firstTokenLifetime time.Duration
	tokensIssued       int
	tokenExpiry        time.Time
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	fake := &fakeGitHub{
		t:        t,
		pageSize: 100,
		installations: []*gh.Installation{
			{ID: new(int64(7)), Account: user("Alice")},
		},
		release: make(chan struct{}),
	}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(fake.server.Close)
	t.Cleanup(func() { close(fake.release) })
	return fake
}

func (f *fakeGitHub) issueToken() (string, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lifetime := time.Hour
	if f.tokensIssued == 0 && f.firstTokenLifetime != 0 {
		lifetime = f.firstTokenLifetime
	}
	f.tokensIssued++
	f.tokenExpiry = time.Now().Add(lifetime)
	return installationToken + "-" + strconv.Itoa(f.tokensIssued), f.tokenExpiry
}

func (f *fakeGitHub) currentAuthorization() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return "token " + installationToken + "-" + strconv.Itoa(f.tokensIssued)
}

func (f *fakeGitHub) answer(w http.ResponseWriter, r *http.Request, answer *response) {
	if answer.reset {
		f.reset(w)
		return
	}
	if answer.abort && answer.status == 0 {
		panic(http.ErrAbortHandler)
	}
	if answer.status != 0 {
		for name, value := range answer.header {
			w.Header().Set(name, value)
		}
		w.WriteHeader(answer.status)
		_, err := io.WriteString(w, answer.body)
		f.check(err)
	}
	if answer.abort {
		f.check(http.NewResponseController(w).Flush())
		panic(http.ErrAbortHandler)
	}
	if !answer.stall {
		return
	}
	if answer.status != 0 {
		f.check(http.NewResponseController(w).Flush())
	}
	select {
	case <-r.Context().Done():
	case <-f.release:
	}
}

func (f *fakeGitHub) reset(w http.ResponseWriter) {
	connection, _, err := http.NewResponseController(w).Hijack()
	f.check(err)
	tcp, ok := connection.(*net.TCPConn)
	if !ok {
		f.t.Error("not a TCP connection")
		return
	}
	f.check(tcp.SetLinger(0))
	f.check(tcp.Close())
}

func (f *fakeGitHub) add(repositories ...*fakeRepository) {
	f.repositories = append(f.repositories, repositories...)
}

func (f *fakeGitHub) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fakeGitHub) resetCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
	f.methods = nil
}

func (f *fakeGitHub) count(prefix string) int {
	count := 0
	for _, call := range f.calls() {
		if strings.HasPrefix(call, prefix) {
			count++
		}
	}
	return count
}

func (f *fakeGitHub) find(owner, name string) *fakeRepository {
	for _, repository := range f.repositories {
		if strings.EqualFold(repository.repository.GetFullName(), owner+"/"+name) {
			return repository
		}
	}
	return nil
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	f.check(err)

	key := r.Method + " " + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	if r.URL.Path == "/graphql" {
		key += " " + string(body)
	}

	f.mu.Lock()
	f.requests = append(f.requests, key)
	f.methods = append(f.methods, r.Method+" "+r.URL.Path)
	intercept := f.intercept
	f.mu.Unlock()

	if intercept != nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		if answer := intercept(key, r); answer != nil {
			f.answer(w, r, answer)
			return
		}
	}

	segments := strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		if bytes.HasPrefix(body, []byte(`{"query":"mutation`)) {
			f.updateRefs(w, r, body)
			return
		}
		f.graphQL(w, body)
	case r.Method == http.MethodPost && len(segments) == 4 && segments[3] == "access_tokens":
		token, expiry := f.issueToken()
		w.WriteHeader(http.StatusCreated)
		f.encode(w).token(f, tokenAnswer{Token: token, ExpiresAt: expiry.Format(time.RFC3339Nano), Permissions: f.permissions})
	case (r.Method == http.MethodPatch || r.Method == http.MethodDelete) && len(segments) == 3 && segments[0] == "repos":
		f.changeRepository(w, r, body, segments[1], segments[2])
	case r.Method != http.MethodGet:
		f.t.Errorf("unexpected request %s", key)
		w.WriteHeader(http.StatusMethodNotAllowed)
	case r.URL.Path == "/app/installations":
		start, end := f.window(w, r, len(f.installations))
		f.encode(w).installations(f, f.installations[start:end])
	case r.Header.Get("Authorization") != f.currentAuthorization():
		f.t.Errorf("request %s is not authenticated as the installation", key)
		w.WriteHeader(http.StatusUnauthorized)
	case r.URL.Path == "/installation/repositories":
		f.installationRepositories(w, r)
	case len(segments) >= 3 && segments[0] == "repos":
		repository := f.find(segments[1], segments[2])
		if repository == nil {
			notFound(w, "Not Found")
			return
		}
		f.serveRepository(w, r, repository, segments[3:])
	default:
		notFound(w, "Not Found")
	}
}

func notFound(w http.ResponseWriter, message string) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":`+strconv.Quote(message)+`}`)
}

func (f *fakeGitHub) installationRepositories(w http.ResponseWriter, r *http.Request) {
	start, end := f.window(w, r, len(f.repositories))
	total := 0
	var listed []*gh.Repository
	for i, repository := range f.repositories {
		if !strings.EqualFold(repository.repository.GetOwner().GetLogin(), "alice") {
			continue
		}
		total++
		if i >= start && i < end {
			entry := *repository.repository
			entry.Parent = nil
			listed = append(listed, &entry)
		}
	}
	if f.totalCount != nil {
		total = *f.totalCount
	}
	f.encode(w).repositoryList(f, &gh.ListRepositories{TotalCount: &total, Repositories: listed})
}

func (f *fakeGitHub) serveRepository(w http.ResponseWriter, r *http.Request, repository *fakeRepository, rest []string) {
	path := strings.Join(rest, "/")
	switch {
	case path == "":
		f.encode(w).repository(f, repository.repository)
	case path == "branches":
		start, end := f.window(w, r, len(repository.branches))
		f.encode(w).branches(f, repository.branches[start:end])
	case path == "activity":
		entries := repository.activityOf(r.URL.Query().Get("ref"))
		start, end := f.cursorWindow(w, r, len(entries))
		f.encode(w).activity(f, entries[start:end])
	case len(rest) > 3 && rest[0] == "git" && rest[1] == "ref" && rest[2] == "heads":
		f.serveRef(w, repository, strings.Join(rest[3:], "/"))
	case path == "pulls":
		f.servePulls(w, r, repository)
	case path == "pulls/comments":
		start, end := f.window(w, r, len(repository.reviewComments))
		f.encode(w).reviewComments(f, repository.reviewComments[start:end])
	case len(rest) == 3 && rest[0] == "pulls" && rest[2] == "reviews":
		reviews := repository.reviews[f.number(rest[1])]
		start, end := f.window(w, r, len(reviews))
		f.encode(w).reviews(f, reviews[start:end])
	case len(rest) == 3 && rest[0] == "pulls" && rest[2] == "comments":
		comments := repository.threadReviewComments[f.number(rest[1])]
		start, end := f.window(w, r, len(comments))
		f.encode(w).reviewComments(f, comments[start:end])
	case len(rest) == 3 && rest[0] == "issues" && rest[2] == "comments":
		comments := repository.threadComments[f.number(rest[1])]
		start, end := f.window(w, r, len(comments))
		f.encode(w).issueComments(f, comments[start:end])
	case len(rest) == 3 && rest[0] == "issues" && rest[2] == "events":
		events := repository.threadEvents[f.number(rest[1])]
		start, end := f.window(w, r, len(events))
		f.encode(w).issueEvents(f, events[start:end])
	case path == "issues":
		start, end := f.window(w, r, len(repository.issues))
		f.encode(w).issues(f, repository.issues[start:end])
	case path == "issues/comments":
		start, end := f.window(w, r, len(repository.issueComments))
		f.encode(w).issueComments(f, repository.issueComments[start:end])
	case path == "issues/events":
		start, end := f.window(w, r, len(repository.issueEvents))
		f.encode(w).issueEvents(f, repository.issueEvents[start:end])
	case len(rest) == 2 && rest[0] == "compare":
		f.serveCompare(w, repository, rest[1])
	case len(rest) == 2 && rest[0] == "commits":
		commit := repository.commits[rest[1]]
		if commit == nil {
			notFound(w, "Not Found")
			return
		}
		f.encode(w).commit(f, commit)
	case len(rest) == 3 && rest[0] == "rules" && rest[1] == "branches":
		f.serveRules(w, r, repository, strings.ReplaceAll(rest[2], "%2F", "/"))
	case len(rest) == 2 && rest[0] == "contents":
		f.serveContents(w, repository, rest[1])
	default:
		notFound(w, "Not Found")
	}
}

func (f *fakeGitHub) number(segment string) int {
	number, err := strconv.Atoi(segment)
	f.check(err)
	return number
}

func (f *fakeGitHub) servePulls(w http.ResponseWriter, r *http.Request, repository *fakeRepository) {
	if r.URL.Query().Get("state") != "all" {
		f.t.Errorf("pulls listed without state=all: %s", r.URL)
	}
	pulls := repository.pulls
	if head := r.URL.Query().Get("head"); head != "" {
		owner, ref, _ := strings.Cut(head, ":")
		pulls = nil
		for _, pull := range repository.pulls {
			if pull.GetHead().GetRef() == ref && strings.EqualFold(pull.GetHead().GetRepo().GetOwner().GetLogin(), owner) {
				pulls = append(pulls, pull)
			}
		}
	}
	start, end := f.window(w, r, len(pulls))
	f.encode(w).pulls(f, pulls[start:end])
}

func (f *fakeGitHub) serveCompare(w http.ResponseWriter, repository *fakeRepository, spec string) {
	base, head, _ := strings.Cut(spec, "...")
	if repository.orphans[head] {
		notFound(w, "No common ancestor between "+base+" and "+head+".")
		return
	}
	status, known := repository.compare[head]
	if !known {
		notFound(w, "Not Found")
		return
	}
	comparison := &gh.CommitsComparison{Status: &status}
	if status == "behind" || status == "identical" {
		comparison.MergeBaseCommit = repository.commits[head]
	} else {
		comparison.MergeBaseCommit = repository.commits[base]
		comparison.Commits = []*gh.RepositoryCommit{repository.commits[head]}
	}
	f.encode(w).comparison(f, comparison)
}

func (f *fakeGitHub) serveRules(w http.ResponseWriter, r *http.Request, repository *fakeRepository, branch string) {
	types := repository.rules[branch]
	start, end := f.window(w, r, len(types))
	var rules []string
	for _, ruleType := range types[start:end] {
		rules = append(rules, `{"type":`+strconv.Quote(ruleType)+`,"ruleset_id":1}`)
	}
	_, err := io.WriteString(w, "["+strings.Join(rules, ",")+"]")
	f.check(err)
}

func (f *fakeGitHub) serveContents(w http.ResponseWriter, repository *fakeRepository, name string) {
	content, ok := repository.files[name]
	if !ok {
		notFound(w, "Not Found")
		return
	}
	kind := "file"
	if override := repository.fileTypes[name]; override != "" {
		kind = override
	}
	if kind == "dir" {
		_, err := io.WriteString(w, "[]")
		f.check(err)
		return
	}
	encoding, encoded := "base64", base64.StdEncoding.EncodeToString([]byte(content))
	if kind == "large" {
		kind, encoding, encoded = "file", "none", ""
	}
	f.encode(w).content(f, &gh.RepositoryContent{Type: &kind, Name: &name, Encoding: &encoding, Content: &encoded})
}

type graphQLRequest struct {
	Query     string `json:"query"`
	Variables struct {
		Owner  string  `json:"owner"`
		Name   string  `json:"name"`
		Cursor *string `json:"cursor"`
		Ref    *string `json:"ref"`
	} `json:"variables"`
}

func (f *fakeGitHub) graphQL(w http.ResponseWriter, body []byte) {
	var request graphQLRequest
	f.check(json.Unmarshal(body, &request))
	if !strings.HasPrefix(request.Query, "query") {
		f.t.Errorf("GraphQL request is not a query: %s", request.Query)
	}
	repository := f.find(request.Variables.Owner, request.Variables.Name)
	if repository == nil {
		_, err := io.WriteString(w, `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","message":"Could not resolve"}]}`)
		f.check(err)
		return
	}
	if request.Variables.Ref != nil {
		f.singleRef(w, repository, *request.Variables.Ref)
		return
	}
	offset := 0
	if request.Variables.Cursor != nil {
		var err error
		offset, err = strconv.Atoi(*request.Variables.Cursor)
		f.check(err)
	}
	var nodes []string
	total, connection := 0, ""
	if strings.Contains(request.Query, "pullRequests(") {
		connection, total = "pullRequests", len(repository.pulls)
		for i := offset; i < total && i < offset+f.pageSize; i++ {
			nodes = append(nodes, f.reviewNode(repository, repository.pulls[i].GetNumber()))
		}
	} else {
		connection, total = "refs", len(repository.branches)
		for i := offset; i < total && i < offset+f.pageSize; i++ {
			nodes = append(nodes, refNode(repository, repository.branches[i].GetName()))
		}
	}
	end := min(offset+f.pageSize, total)
	_, err := io.WriteString(w, `{"data":{"repository":{"`+connection+`":{"pageInfo":{"hasNextPage":`+
		strconv.FormatBool(end < total)+`,"endCursor":"`+strconv.Itoa(end)+`"},"nodes":[`+strings.Join(nodes, ",")+`]}}}}`)
	f.check(err)
}

func (f *fakeGitHub) reviewNode(repository *fakeRepository, number int) string {
	reviews := repository.reviews[number]
	var nodes []string
	for _, review := range reviews[:min(len(reviews), f.pageSize)] {
		author := "null"
		if review.User != nil {
			author = `{"login":` + strconv.Quote(review.User.GetLogin()) + `,"__typename":` + strconv.Quote(review.User.GetType()) + `}`
		}
		submitted := "null"
		if review.SubmittedAt != nil {
			submitted = strconv.Quote(review.SubmittedAt.Format(time.RFC3339))
		}
		nodes = append(nodes, `{"author":`+author+`,"submittedAt":`+submitted+`}`)
	}
	return `{"number":` + strconv.Itoa(number) + `,"reviews":{"pageInfo":{"hasNextPage":` +
		strconv.FormatBool(len(reviews) > f.pageSize) + `},"nodes":[` + strings.Join(nodes, ",") + `]}}`
}

func refNode(repository *fakeRepository, branch string) string {
	var nodes []string
	for _, pull := range repository.crossPulls {
		if pull.branch == branch {
			nodes = append(nodes, `{"number":`+strconv.Itoa(pull.number)+`,"baseRepository":{"nameWithOwner":`+strconv.Quote(pull.base)+`}}`)
		}
	}
	return `{"name":` + strconv.Quote(branch) + `,"associatedPullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[` +
		strings.Join(nodes, ",") + `]}}`
}

func (f *fakeGitHub) window(w http.ResponseWriter, r *http.Request, length int) (int, int) {
	page := 1
	if value := r.URL.Query().Get("page"); value != "" {
		var err error
		page, err = strconv.Atoi(value)
		f.check(err)
	}
	start := min((page-1)*f.pageSize, length)
	end := min(start+f.pageSize, length)
	if end < length {
		f.link(w, r, "page", strconv.Itoa(page+1))
	}
	return start, end
}

func (f *fakeGitHub) cursorWindow(w http.ResponseWriter, r *http.Request, length int) (int, int) {
	start := 0
	if value := r.URL.Query().Get("after"); value != "" {
		var err error
		start, err = strconv.Atoi(value)
		f.check(err)
	}
	end := min(start+f.pageSize, length)
	if end < length {
		f.link(w, r, "after", strconv.Itoa(end))
	}
	return start, end
}

func (f *fakeGitHub) link(w http.ResponseWriter, r *http.Request, parameter, value string) {
	next := *r.URL
	query := next.Query()
	query.Set(parameter, value)
	next.RawQuery = query.Encode()
	w.Header().Set("Link", "<"+f.server.URL+next.String()+`>; rel="next"`)
}

func (f *fakeGitHub) check(err error) {
	if err != nil {
		f.t.Error(err)
	}
}

type encoder struct{ *json.Encoder }

func (f *fakeGitHub) encode(w io.Writer) encoder {
	return encoder{json.NewEncoder(w)}
}

func (e encoder) token(f *fakeGitHub, value tokenAnswer) { f.check(e.Encode(value)) }
func (e encoder) ref(f *fakeGitHub, value *gh.Reference) { f.check(e.Encode(value)) }
func (e encoder) installations(f *fakeGitHub, value []*gh.Installation) {
	f.check(e.Encode(value))
}
func (e encoder) repositoryList(f *fakeGitHub, value *gh.ListRepositories) {
	f.check(e.Encode(value))
}
func (e encoder) repository(f *fakeGitHub, value *gh.Repository) { f.check(e.Encode(value)) }
func (e encoder) branches(f *fakeGitHub, value []*gh.Branch)     { f.check(e.Encode(value)) }
func (e encoder) activity(f *fakeGitHub, value []*gh.RepositoryActivity) {
	f.check(e.Encode(value))
}
func (e encoder) pulls(f *fakeGitHub, value []*gh.PullRequest) { f.check(e.Encode(value)) }
func (e encoder) reviewComments(f *fakeGitHub, value []*gh.PullRequestComment) {
	f.check(e.Encode(value))
}
func (e encoder) reviews(f *fakeGitHub, value []*gh.PullRequestReview) { f.check(e.Encode(value)) }
func (e encoder) issues(f *fakeGitHub, value []*gh.Issue)              { f.check(e.Encode(value)) }
func (e encoder) issueComments(f *fakeGitHub, value []*gh.IssueComment) {
	f.check(e.Encode(value))
}
func (e encoder) issueEvents(f *fakeGitHub, value []*gh.IssueEvent) { f.check(e.Encode(value)) }
func (e encoder) comparison(f *fakeGitHub, value *gh.CommitsComparison) {
	f.check(e.Encode(value))
}
func (e encoder) commit(f *fakeGitHub, value *gh.RepositoryCommit)   { f.check(e.Encode(value)) }
func (e encoder) content(f *fakeGitHub, value *gh.RepositoryContent) { f.check(e.Encode(value)) }

var testKey = sync.OnceValues(func() (*rsa.PrivateKey, error) {
	return rsa.GenerateKey(rand.Reader, 2048)
})

func privateKeyFile(t *testing.T) string {
	t.Helper()
	key, err := testKey()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "app.pem")
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type sleeps struct {
	mu        sync.Mutex
	durations []time.Duration
}

func (s *sleeps) sleep(ctx context.Context, duration time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.durations = append(s.durations, duration)
	return ctx.Err()
}

func (f *fakeGitHub) options(sleeper *sleeps) github.Options {
	return github.Options{
		BaseURL: f.server.URL,
		Sleep:   sleeper.sleep,
		Now:     func() time.Time { return epoch },
	}
}

func (f *fakeGitHub) connect(sleeper *sleeps) *github.Forge {
	f.t.Helper()
	return f.connectWith(f.options(sleeper))
}

func (f *fakeGitHub) connectWith(options github.Options) *github.Forge {
	f.t.Helper()
	account := config.Account{Name: "alice", AppID: 1, PrivateKeyFile: privateKeyFile(f.t)}
	connected, err := github.New(context.Background(), account, options)
	if err != nil {
		f.t.Fatalf("New(): %v", err)
	}
	f.resetCalls()
	return connected
}

func newRepository(id int64, fullName string) *fakeRepository {
	owner, name, _ := strings.Cut(fullName, "/")
	return &fakeRepository{
		repository: &gh.Repository{
			ID:            &id,
			NodeID:        new("R_" + strconv.FormatInt(id, 10)),
			Name:          &name,
			FullName:      &fullName,
			Owner:         user(owner),
			Visibility:    new("public"),
			Fork:          new(false),
			Archived:      new(false),
			DefaultBranch: new("main"),
			CreatedAt:     stamp(1),
			ForksCount:    new(0),
		},
		reviews:              map[int][]*gh.PullRequestReview{},
		threadEvents:         map[int][]*gh.IssueEvent{},
		threadComments:       map[int][]*gh.IssueComment{},
		threadReviewComments: map[int][]*gh.PullRequestComment{},
		commits:              map[string]*gh.RepositoryCommit{},
		compare:              map[string]string{},
		orphans:              map[string]bool{},
		rules:                map[string][]string{},
		files:                map[string]string{},
		fileTypes:            map[string]string{},
	}
}

func (r *fakeRepository) forkOf(parent *fakeRepository) *fakeRepository {
	r.repository.Fork = new(true)
	r.repository.Parent = parent.repository
	return r
}

func (r *fakeRepository) branch(name, sha, status string, author *gh.User, authored int) *fakeRepository {
	r.branches = append(r.branches, &gh.Branch{
		Name:      &name,
		Commit:    &gh.RepositoryCommit{SHA: &sha},
		Protected: new(false),
	})
	r.commits[sha] = &gh.RepositoryCommit{
		SHA:    &sha,
		Author: author,
		Commit: &gh.Commit{Author: &gh.CommitAuthor{Date: stamp(authored)}},
	}
	r.compare[sha] = status
	return r
}

func (r *fakeRepository) activityBy(kind, branch string, actor *gh.User, at int) *fakeRepository {
	entry := &gh.RepositoryActivity{
		ActivityType: kind,
		Ref:          "refs/heads/" + branch,
		Timestamp:    stamp(at),
	}
	if actor != nil {
		entry.Actor = &gh.RepositoryActor{Login: actor.Login, Type: actor.Type}
	}
	r.activity = append(r.activity, entry)
	return r
}

func pull(number int, head *fakeRepository, headRef, sha string, base *fakeRepository, baseRef string) *gh.PullRequest {
	return &gh.PullRequest{
		Number:    &number,
		State:     new("open"),
		CreatedAt: stamp(number),
		User:      user("alice"),
		Head:      &gh.PullRequestBranch{Ref: &headRef, SHA: &sha, Repo: head.repository},
		Base:      &gh.PullRequestBranch{Ref: &baseRef, Repo: base.repository},
	}
}

func mergedPull(p *gh.PullRequest) *gh.PullRequest {
	p.State = new("closed")
	p.MergedAt = stamp(2)
	return p
}

func closedPull(p *gh.PullRequest) *gh.PullRequest {
	p.State = new("closed")
	return p
}

func listed(r *fakeRepository) forge.Repository {
	return forge.Repository{
		ID:    forge.RepositoryID(strconv.FormatInt(r.repository.GetID(), 10)),
		Owner: r.repository.GetOwner().GetLogin(),
		Name:  r.repository.GetName(),
	}
}
