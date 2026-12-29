package notify_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/notify"
)

type sentRequest struct {
	Method      string
	Path        string
	ContentType string
	URLs        []string `json:"urls"`
	Tag         *string  `json:"tag"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	Type        string   `json:"type"`
	Format      string   `json:"format"`
}

type appriseStub struct {
	*httptest.Server
	mutex    sync.Mutex
	requests []sentRequest
	status   func(sentRequest) int
}

func newAppriseStub(t *testing.T, status func(sentRequest) int) *appriseStub {
	t.Helper()
	stub := &appriseStub{status: status}
	stub.Server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		sent := sentRequest{Method: request.Method, Path: request.URL.Path, ContentType: request.Header.Get("Content-Type")}
		if err := json.NewDecoder(request.Body).Decode(&sent); err != nil {
			t.Errorf("decode request: %v", err)
		}
		stub.mutex.Lock()
		stub.requests = append(stub.requests, sent)
		stub.mutex.Unlock()
		writer.WriteHeader(stub.status(sent))
	}))
	t.Cleanup(stub.Close)
	return stub
}

func (s *appriseStub) sent() []sentRequest {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return slices.Clone(s.requests)
}

func (s *appriseStub) bodies() []string {
	var bodies []string
	for _, request := range s.sent() {
		bodies = append(bodies, request.Body)
	}
	return bodies
}

func always(status int) func(sentRequest) int {
	return func(sentRequest) int { return status }
}

func keyed(url string, maxBodyLength int) config.Apprise {
	return config.Apprise{URL: url, Key: "bookkeeper", Tag: "info", MaxBodyLength: maxBodyLength}
}

func newClient(t *testing.T, settings config.Apprise) *notify.Client {
	t.Helper()
	client, err := notify.NewClient(settings, time.FixedZone("CET", 3600))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client
}

func staleBranch(id notify.ID, repository, branch string) notify.Notice {
	return notify.Notice{ID: id, Item: notify.Item{Repository: repository, Branch: branch}, Action: config.ActionNotify}
}

func assertIDs(t *testing.T, got []notify.ID, want ...notify.ID) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("delivered IDs = %q, want %q", got, want)
	}
}

func TestSendNothingToSaySendsNothing(t *testing.T) {
	stub := newAppriseStub(t, always(http.StatusOK))

	delivered, err := newClient(t, keyed(stub.URL, 8000)).Send(context.Background(), notify.Digest{})

	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	assertIDs(t, delivered)
	if requests := stub.sent(); len(requests) != 0 {
		t.Errorf("sent %d requests, want none", len(requests))
	}
}

func TestSendToSavedConfiguration(t *testing.T) {
	stub := newAppriseStub(t, always(http.StatusOK))
	digest := notify.Digest{Notices: []notify.Notice{staleBranch("n1", "o/r", "old")}}

	delivered, err := newClient(t, keyed(stub.URL+"/apprise/", 8000)).Send(context.Background(), digest)

	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	assertIDs(t, delivered, "n1")
	request := stub.sent()[0]
	if request.Method != http.MethodPost || request.Path != "/apprise/notify/bookkeeper" {
		t.Errorf("request = %s %s", request.Method, request.Path)
	}
	if request.ContentType != "application/json" || request.Type != "info" || request.Format != "text" {
		t.Errorf("content type %q, type %q, format %q", request.ContentType, request.Type, request.Format)
	}
	if request.Tag == nil || *request.Tag != "info" || request.URLs != nil {
		t.Errorf("tag = %v, urls = %q", request.Tag, request.URLs)
	}
	if request.Title != "bookkeeper" {
		t.Errorf("title = %q", request.Title)
	}
}

func TestSendOmitsUnsetTag(t *testing.T) {
	stub := newAppriseStub(t, always(http.StatusOK))
	settings := keyed(stub.URL, 8000)
	settings.Tag = ""

	_, err := newClient(t, settings).Send(context.Background(), notify.Digest{Notices: []notify.Notice{staleBranch("n1", "o/r", "old")}})

	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if tag := stub.sent()[0].Tag; tag != nil {
		t.Errorf("tag = %q, want omitted", *tag)
	}
}

func TestSendToStatelessURLs(t *testing.T) {
	stub := newAppriseStub(t, always(http.StatusOK))
	settings := config.Apprise{URL: stub.URL, URLs: []string{"json://one", "json://two"}, MaxBodyLength: 8000}

	_, err := newClient(t, settings).Send(context.Background(), notify.Digest{Notices: []notify.Notice{staleBranch("n1", "o/r", "old")}})

	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	request := stub.sent()[0]
	if request.Path != "/notify" {
		t.Errorf("path = %q", request.Path)
	}
	if !slices.Equal(request.URLs, settings.URLs) || request.Tag != nil {
		t.Errorf("urls = %q, tag = %v", request.URLs, request.Tag)
	}
}

func TestSendRendersDigestGroupedByRepository(t *testing.T) {
	stub := newAppriseStub(t, always(http.StatusOK))
	due := time.Date(2026, time.March, 1, 23, 30, 0, 0, time.UTC)
	branch := func(repository, name string) notify.Item {
		return notify.Item{Repository: repository, Branch: name}
	}
	digest := notify.Digest{
		Notices: []notify.Notice{
			{ID: "exact", Item: branch("o/b", "exact"), Action: config.ActionDelete, Due: notify.Due{Kind: notify.DueExact, At: due}},
			{ID: "after", Item: branch("o/a", "after"), Action: config.ActionDelete, Due: notify.Due{Kind: notify.DueOnOrAfter, At: due}},
			{ID: "next", Item: branch("o/b", "next"), Action: config.ActionDelete, Due: notify.Due{Kind: notify.DueNextRun, At: due}},
			{ID: "repo", Item: notify.Item{Repository: "o/a"}, Action: config.ActionArchive, Due: notify.Due{Kind: notify.DueExact, At: due}},
			staleBranch("only", "o/b", "only"),
		},
		Completed: []notify.CompletedAction{
			{ID: "gone", Item: branch("o/b", "gone"), Action: config.ActionDelete, Tip: "0123456789abcdef0123456789abcdef01234567"},
			{ID: "archived", Item: notify.Item{Repository: "o/c"}, Action: config.ActionArchive},
		},
		Queued: []notify.QueuedAction{
			{ID: "queued", Item: branch("o/b", "queued"), Action: config.ActionDelete},
			{ID: "queuedrepo", Item: notify.Item{Repository: "o/c"}, Action: config.ActionDelete},
		},
		Problems: []notify.Problem{
			{ID: "repoproblem", Repository: "o/a", Message: "invalid bookkeeper.yaml:\n  unknown key"},
			{ID: "general", Message: "account x has no installation"},
		},
	}

	delivered, err := newClient(t, keyed(stub.URL, 8000)).Send(context.Background(), digest)

	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	want := `General
- problem: account x has no installation

o/a
- branch after will be deleted on or after 2026-03-02
- repository will be archived at 2026-03-02 00:30 CET
- problem: invalid bookkeeper.yaml: unknown key

o/b
- deleted branch gone (was 0123456789abcdef0123456789abcdef01234567)
- branch exact will be deleted at 2026-03-02 00:30 CET
- branch next will be deleted on the next run
- branch only is stale; no action will be taken
- branch queued is queued to be deleted in a later run

o/c
- archived repository
- repository is queued to be deleted in a later run`
	if bodies := stub.bodies(); len(bodies) != 1 || bodies[0] != want {
		t.Errorf("bodies = %q, want %q", bodies, want)
	}
	assertIDs(t, delivered, "general", "after", "repo", "repoproblem", "gone", "exact", "next", "only", "queued", "archived", "queuedrepo")
}

func TestSendOnlyStatusOKCountsAsDelivered(t *testing.T) {
	for _, status := range []int{
		http.StatusCreated,
		http.StatusNoContent,
		http.StatusBadRequest,
		http.StatusNotFound,
		http.StatusFailedDependency,
		http.StatusInternalServerError,
	} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			stub := newAppriseStub(t, always(status))

			delivered, err := newClient(t, keyed(stub.URL, 8000)).Send(context.Background(), notify.Digest{Notices: []notify.Notice{staleBranch("n1", "o/r", "old")}})

			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) {
				t.Errorf("error = %v, want status %d", err, status)
			}
			assertIDs(t, delivered)
		})
	}
}

func TestSendDoesNotFollowRedirects(t *testing.T) {
	target := newAppriseStub(t, always(http.StatusOK))
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			redirect := httptest.NewServer(http.RedirectHandler(target.URL, status))
			t.Cleanup(redirect.Close)

			delivered, err := newClient(t, keyed(redirect.URL, 8000)).Send(context.Background(), notify.Digest{Notices: []notify.Notice{staleBranch("n1", "o/r", "old")}})

			if err == nil {
				t.Error("Send succeeded, want error")
			}
			assertIDs(t, delivered)
			if requests := target.sent(); len(requests) != 0 {
				t.Errorf("redirect target received %d requests", len(requests))
			}
		})
	}
}

func TestSendErrorsDoNotRevealSecrets(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	settings := map[string]config.Apprise{
		"saved":     {URL: strings.Replace(closed.URL, "//", "//user-secret:password-secret@", 1), Key: "key-secret", MaxBodyLength: 8000},
		"stateless": {URL: closed.URL, URLs: []string{"json://token-secret@host"}, MaxBodyLength: 8000},
	}
	for name, destination := range settings {
		t.Run(name, func(t *testing.T) {
			delivered, err := newClient(t, destination).Send(context.Background(), notify.Digest{Notices: []notify.Notice{staleBranch("n1", "o/r", "old")}})

			if err == nil {
				t.Fatal("Send succeeded, want error")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error reveals a secret: %v", err)
			}
			assertIDs(t, delivered)
		})
	}
}

func TestSendSplitsBetweenItems(t *testing.T) {
	stub := newAppriseStub(t, always(http.StatusOK))
	digest := notify.Digest{Notices: []notify.Notice{
		staleBranch("a", "o/r", "aaaa"),
		staleBranch("b", "o/r", "bbbb"),
		staleBranch("c", "o/r", "cccc"),
		staleBranch("d", "o/s", "dddd"),
	}}
	const limit = 100

	delivered, err := newClient(t, keyed(stub.URL, limit)).Send(context.Background(), digest)

	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	assertIDs(t, delivered, "a", "b", "c", "d")
	want := []string{
		"o/r\n- branch aaaa is stale; no action will be taken\n- branch bbbb is stale; no action will be taken",
		"o/r\n- branch cccc is stale; no action will be taken",
		"o/s\n- branch dddd is stale; no action will be taken",
	}
	if bodies := stub.bodies(); !slices.Equal(bodies, want) {
		t.Errorf("bodies = %q, want %q", bodies, want)
	}
	for index, request := range stub.sent() {
		if length := utf8.RuneCountInString(request.Body); length > limit {
			t.Errorf("body %d has length %d", index, length)
		}
		if title := "bookkeeper (" + strconv.Itoa(index+1) + "/3)"; request.Title != title {
			t.Errorf("title = %q, want %q", request.Title, title)
		}
	}
}

func TestSendBodyOfExactlyTheLimitIsNotSplit(t *testing.T) {
	stub := newAppriseStub(t, always(http.StatusOK))
	digest := notify.Digest{Notices: []notify.Notice{staleBranch("a", "o/r", "éééé"), staleBranch("b", "o/s", "üüüü")}}
	want := "o/r\n- branch éééé is stale; no action will be taken\n\no/s\n- branch üüüü is stale; no action will be taken"

	_, err := newClient(t, keyed(stub.URL, utf8.RuneCountInString(want))).Send(context.Background(), digest)

	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if bodies := stub.bodies(); !slices.Equal(bodies, []string{want}) {
		t.Errorf("bodies = %q, want %q", bodies, want)
	}
}

func TestSendFailedPartLeavesOnlyItsItemsUndelivered(t *testing.T) {
	stub := newAppriseStub(t, func(request sentRequest) int {
		if strings.Contains(request.Body, "bbbb") {
			return http.StatusFailedDependency
		}
		return http.StatusOK
	})
	digest := notify.Digest{Notices: []notify.Notice{
		staleBranch("a", "o/r", "aaaa"),
		staleBranch("b", "o/r", "bbbb"),
		staleBranch("c", "o/r", "cccc"),
	}}

	delivered, err := newClient(t, keyed(stub.URL, 60)).Send(context.Background(), digest)

	if err == nil {
		t.Error("Send succeeded, want error")
	}
	assertIDs(t, delivered, "a", "c")
	if requests := stub.sent(); len(requests) != 3 {
		t.Errorf("sent %d requests, want 3", len(requests))
	}
}

func oversizedDigest() (notify.Digest, string) {
	message := strings.Repeat("0123456789", 20)
	return notify.Digest{
		Notices:  []notify.Notice{staleBranch("after", "o/r", "next")},
		Problems: []notify.Problem{{ID: "long", Message: message}},
	}, "General\n- problem: " + message
}

func TestSendItemLongerThanLimitIsSpreadOverMessagesUntruncated(t *testing.T) {
	stub := newAppriseStub(t, always(http.StatusOK))
	digest, whole := oversizedDigest()
	const limit = 60

	delivered, err := newClient(t, keyed(stub.URL, limit)).Send(context.Background(), digest)

	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	assertIDs(t, delivered, "long", "after")
	bodies := stub.bodies()
	if len(bodies) != 5 || strings.Join(bodies[:4], "") != whole {
		t.Fatalf("bodies = %q, want %q spread over the first four of five", bodies, whole)
	}
	for _, body := range bodies {
		if utf8.RuneCountInString(body) > limit {
			t.Errorf("body %q is longer than %d", body, limit)
		}
	}
	if want := "o/r\n- branch next is stale; no action will be taken"; bodies[4] != want {
		t.Errorf("last body = %q, want %q", bodies[4], want)
	}
}

func TestSendItemLongerThanLimitIsUndeliveredIfAnyPieceFails(t *testing.T) {
	for piece := range 4 {
		t.Run(strconv.Itoa(piece), func(t *testing.T) {
			title := "bookkeeper (" + strconv.Itoa(piece+1) + "/5)"
			stub := newAppriseStub(t, func(request sentRequest) int {
				if request.Title == title {
					return http.StatusInternalServerError
				}
				return http.StatusOK
			})
			digest, _ := oversizedDigest()

			delivered, err := newClient(t, keyed(stub.URL, 60)).Send(context.Background(), digest)

			if err == nil {
				t.Error("Send succeeded, want error")
			}
			assertIDs(t, delivered, "after")
		})
	}
}

func TestSendRepeatedIDIsDeliveredOnlyIfEveryEntryIs(t *testing.T) {
	stub := newAppriseStub(t, func(request sentRequest) int {
		if strings.Contains(request.Body, "bbbb") {
			return http.StatusInternalServerError
		}
		return http.StatusOK
	})
	digest := notify.Digest{Notices: []notify.Notice{staleBranch("same", "o/r", "aaaa"), staleBranch("same", "o/r", "bbbb")}}

	delivered, err := newClient(t, keyed(stub.URL, 60)).Send(context.Background(), digest)

	if err == nil {
		t.Error("Send succeeded, want error")
	}
	assertIDs(t, delivered)
}

func TestNewClientRejectsUnusableSettings(t *testing.T) {
	valid := keyed("http://apprise", 8000)
	for name, change := range map[string]func(*config.Apprise){
		"missing url":            func(a *config.Apprise) { a.URL = "" },
		"url without scheme":     func(a *config.Apprise) { a.URL = "apprise:8000" },
		"url without host":       func(a *config.Apprise) { a.URL = "http://" },
		"unparsable url":         func(a *config.Apprise) { a.URL = "http://user:password-secret@%zz" },
		"neither key nor urls":   func(a *config.Apprise) { a.Key = "" },
		"both key and urls":      func(a *config.Apprise) { a.URLs = []string{"json://token-secret@host"} },
		"non-positive body size": func(a *config.Apprise) { a.MaxBodyLength = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			settings := valid
			change(&settings)

			_, err := notify.NewClient(settings, time.UTC)

			if err == nil {
				t.Fatal("NewClient succeeded, want error")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error reveals a secret: %v", err)
			}
		})
	}
}
