package runner_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/countdown"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/fake"
	"github.com/aaronkyriesenbach/bookkeeper/internal/notify"
	"github.com/aaronkyriesenbach/bookkeeper/internal/runner"
	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

const (
	daily     = "0 0 * * *"
	sixHourly = "0 */6 * * *"
	day       = 24 * time.Hour
)

var (
	epoch      = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	farFuture  = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
	everything = forge.Capabilities{DeleteBranch: true, ArchiveRepository: true, DeleteRepository: true}
)

func at(days int) time.Time {
	return epoch.Add(time.Duration(days) * day)
}

func date(days int) string {
	return at(days).Format("2006-01-02 15:04 MST")
}

type apprise struct {
	server *httptest.Server

	mu     sync.Mutex
	status int
	bodies []string
}

func newApprise(t *testing.T) *apprise {
	t.Helper()
	a := &apprise{status: http.StatusOK}
	a.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.status == http.StatusOK {
			a.bodies = append(a.bodies, message.Body)
		}
		w.WriteHeader(a.status)
	}))
	t.Cleanup(a.server.Close)
	return a
}

func (a *apprise) answer(status int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status = status
}

func (a *apprise) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var lines []string
	for _, body := range a.bodies {
		for line := range strings.SplitSeq(body, "\n") {
			if item, ok := strings.CutPrefix(line, "- "); ok {
				lines = append(lines, item)
			}
		}
	}
	a.bodies = nil
	return lines
}

type harness struct {
	t       *testing.T
	config  config.Config
	apprise *apprise
	forges  map[string]forge.Forge
	logs    *bytes.Buffer
	result  runner.Result
	err     error
}

func newHarness(t *testing.T, expression string, accounts ...string) *harness {
	t.Helper()
	return newHarnessWith(t, expression, "", accounts...)
}

func newHarnessWith(t *testing.T, expression, extra string, accounts ...string) *harness {
	t.Helper()
	t.Parallel()
	if len(accounts) == 0 {
		accounts = []string{"alice"}
	}
	server := newApprise(t)
	listed := make([]string, len(accounts))
	for index, account := range accounts {
		listed[index] = fmt.Sprintf("{name: %s, appId: 1, privateKeyFile: unused}", account)
	}
	loaded, err := config.Parse(fmt.Appendf(nil, `
dryRun: false
schedule: %q
stateFile: %q
forge: {type: github, accounts: [%s]}
apprise: {url: %q, key: bookkeeper}
%s`, expression, filepath.Join(t.TempDir(), "state.db"), strings.Join(listed, ", "), server.server.URL, extra))
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, config: loaded, apprise: server, forges: map[string]forge.Forge{}, logs: &bytes.Buffer{}}
}

func (h *harness) fake(account string, snapshots ...forge.Snapshot) *fake.Forge {
	created := fake.New(everything, snapshots...)
	h.forges[account] = created
	return created
}

func (h *harness) runner(now time.Time) runner.Runner {
	h.t.Helper()
	var parsed *schedule.Schedule
	if h.config.Schedule != "" {
		var err error
		if parsed, err = schedule.Parse(h.config.Schedule, time.UTC); err != nil {
			h.t.Fatal(err)
		}
	}
	notifier, err := notify.NewClient(*h.config.Apprise, time.UTC)
	if err != nil {
		h.t.Fatal(err)
	}
	var accounts []runner.Account
	for _, account := range h.config.Forge.Accounts {
		accounts = append(accounts, runner.Account{Name: account.Name, Connect: func(context.Context) (forge.Forge, error) {
			connected, ok := h.forges[account.Name]
			if !ok {
				return nil, fmt.Errorf("the app has no installation on %s", account.Name)
			}
			return connected, nil
		}})
	}
	return runner.Runner{
		Config:   h.config,
		Schedule: parsed,
		Accounts: accounts,
		Notifier: notifier,
		Now:      func() time.Time { return now },
		Log:      slog.New(slog.NewJSONHandler(h.logs, nil)),
	}
}

func (h *harness) run(now time.Time) []string {
	h.t.Helper()
	h.logs.Reset()
	h.result, h.err = h.runner(now).Run(context.Background())
	if h.err != nil {
		h.t.Fatalf("run at %s: %v", now, h.err)
	}
	return h.apprise.take()
}

func (h *harness) runDays(from, to int) []string {
	h.t.Helper()
	var lines []string
	for number := from; number <= to; number++ {
		lines = append(lines, h.run(at(number).Add(3*time.Second))...)
	}
	return lines
}

func (h *harness) read(use func(state *store.Store)) {
	h.t.Helper()
	state, err := store.OpenReadOnly(h.config.StateFile)
	if err != nil {
		h.t.Fatal(err)
	}
	use(state)
	if err := state.Close(); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) countdown(repository, branch string) (countdown.State, bool) {
	h.t.Helper()
	var state countdown.State
	var found bool
	h.read(func(opened *store.Store) {
		var err error
		state, found, err = opened.Countdown(store.Item{Repository: forge.RepositoryID(repository), Branch: branch})
		if err != nil {
			h.t.Fatal(err)
		}
	})
	return state, found
}

type audited struct {
	branch string
	tip    string
	result string
}

func (h *harness) audit() []audited {
	h.t.Helper()
	db, err := sql.Open("sqlite", h.config.StateFile)
	if err != nil {
		h.t.Fatal(err)
	}
	rows, err := db.Query("SELECT branch, tip, result FROM actions ORDER BY id")
	if err != nil {
		h.t.Fatal(err)
	}
	var actions []audited
	for rows.Next() {
		var action audited
		if err := rows.Scan(&action.branch, &action.tip, &action.result); err != nil {
			h.t.Fatal(err)
		}
		actions = append(actions, action)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		h.t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		h.t.Fatal(err)
	}
	return actions
}

func (h *harness) stateBytes() []byte {
	h.t.Helper()
	content, err := os.ReadFile(h.config.StateFile)
	if err != nil {
		h.t.Fatal(err)
	}
	return content
}

func repository(id, name string, branches ...forge.Branch) forge.Snapshot {
	owner, short, _ := strings.Cut(name, "/")
	main := branch("main", farFuture)
	main.Default = true
	return forge.Snapshot{
		Repository: forge.Repository{
			ID:            forge.RepositoryID(id),
			Owner:         owner,
			Name:          short,
			Visibility:    forge.VisibilityPublic,
			DefaultBranch: "main",
			CreatedAt:     epoch,
		},
		Branches: append([]forge.Branch{main}, branches...),
	}
}

func branch(name string, activity time.Time) forge.Branch {
	return forge.Branch{
		Name:           name,
		Tip:            "sha-" + name,
		HeadAuthor:     forge.Actor{Login: "alice"},
		HeadAuthoredAt: activity,
		Merged:         forge.MergeStatus{ContainedInDefault: true},
	}
}

func deleted(mutations []fake.Call) []string {
	var names []string
	for _, call := range mutations {
		if call.Method == fake.MethodDeleteBranch {
			names = append(names, call.Branch)
		}
	}
	return names
}

func containing(lines []string, part string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return !strings.Contains(line, part) })
}

func expectLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("messages:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}
