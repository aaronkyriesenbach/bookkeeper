package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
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
)

const oldDate = "2020-01-01T00:00:00Z"

const repositoryAnswer = `{"id":1,"name":"one","full_name":"alice/one","owner":{"login":"alice","type":"User"},` +
	`"visibility":"public","fork":false,"archived":false,"default_branch":"main","topics":[],` +
	`"created_at":"` + oldDate + `","forks_count":0}`

type gitHub struct {
	server *httptest.Server

	mu      sync.Mutex
	methods []string
}

func newGitHub(t *testing.T) *gitHub {
	t.Helper()
	fake := &gitHub{}
	heads := map[string]string{"main": "sha-main", "old-feature": "sha-old", "fresh-feature": "sha-fresh"}
	authored := map[string]string{"sha-main": oldDate, "sha-old": oldDate, "sha-fresh": time.Now().UTC().Format(time.RFC3339)}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.methods = append(fake.methods, r.Method+" "+r.URL.Path)
		fake.mu.Unlock()
		answer := func(status int, body string) {
			w.WriteHeader(status)
			if _, err := io.WriteString(w, body); err != nil {
				t.Error(err)
			}
		}
		rest := strings.TrimPrefix(r.URL.Path, "/repos/alice/one")
		switch {
		case r.URL.Path == "/app/installations":
			answer(http.StatusOK, `[{"id":7,"account":{"login":"alice","type":"User"}}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
			answer(http.StatusCreated, `{"token":"t","expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`)
		case r.Method != http.MethodGet:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			answer(http.StatusMethodNotAllowed, `{}`)
		case r.URL.Path == "/installation/repositories":
			answer(http.StatusOK, `{"total_count":1,"repositories":[`+repositoryAnswer+`]}`)
		case rest == "":
			answer(http.StatusOK, repositoryAnswer)
		case rest == "/branches":
			var branches []string
			for name, sha := range heads {
				branches = append(branches, fmt.Sprintf(`{"name":%q,"commit":{"sha":%q},"protected":false}`, name, sha))
			}
			answer(http.StatusOK, "["+strings.Join(branches, ",")+"]")
		case strings.HasPrefix(rest, "/compare/"):
			_, tip, _ := strings.Cut(rest, "...")
			status := "behind"
			if tip == "sha-main" {
				status = "identical"
			}
			answer(http.StatusOK, fmt.Sprintf(
				`{"status":%q,"merge_base_commit":{"sha":%q,"author":{"login":"alice","type":"User"},"commit":{"author":{"date":%q}}}}`,
				status, tip, authored[tip]))
		case strings.HasPrefix(rest, "/contents/"):
			answer(http.StatusNotFound, `{"message":"Not Found"}`)
		case slices.Contains([]string{"/activity", "/pulls", "/issues", "/issues/comments", "/pulls/comments", "/issues/events"}, rest),
			strings.HasPrefix(rest, "/rules/branches/"):
			answer(http.StatusOK, `[]`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			answer(http.StatusNotFound, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (g *gitHub) mutations() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(g.methods), func(request string) bool {
		return strings.HasPrefix(request, "GET ") || strings.HasSuffix(request, "/access_tokens")
	})
}

type apprise struct {
	server *httptest.Server

	mu     sync.Mutex
	bodies []string
}

func newApprise(t *testing.T) *apprise {
	t.Helper()
	fake := &apprise{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var message struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.bodies = append(fake.bodies, message.Body)
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (a *apprise) take() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := strings.Join(a.bodies, "\n")
	a.bodies = nil
	return all
}

func privateKeyFile(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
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

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func configFor(t *testing.T, dryRun bool, stateFile, keyFile, appriseURL string) string {
	t.Helper()
	return writeConfig(t, fmt.Sprintf(`
dryRun: %s
schedule: "0 */6 * * *"
timezone: Europe/Paris
stateFile: %q
forge:
  type: github
  accounts:
    - {name: alice, appId: 1, privateKeyFile: %q}
apprise: {url: %q, key: bookkeeper}
`, strconv.FormatBool(dryRun), stateFile, keyFile, appriseURL))
}

type output struct {
	stdout bytes.Buffer
	stderr bytes.Buffer
}

func execute(baseURL string, arguments ...string) (int, *output) {
	captured := &output{}
	command := app{stdout: &captured.stdout, stderr: &captured.stderr, githubBaseURL: baseURL}
	return command.execute(context.Background(), arguments), captured
}

func TestRunAgainstGitHubInDryRunAndLive(t *testing.T) {
	github := newGitHub(t)
	notifications := newApprise(t)
	keyFile := privateKeyFile(t)
	stateFile := filepath.Join(t.TempDir(), "state.db")

	dry := configFor(t, true, stateFile, keyFile, notifications.server.URL)
	code, got := execute(github.server.URL, "run", "--config", dry)

	if code != exitSuccess {
		t.Fatalf("dry run: exit %d\n%s%s", code, &got.stdout, &got.stderr)
	}
	for _, want := range []string{
		`"msg":"notice due","repository":"alice/one","branch":"old-feature"`,
		`"branch":"fresh-feature","status":"active"`,
		`"branch":"main","status":"ineligible","reason":"default branch"`,
	} {
		if !strings.Contains(got.stdout.String(), want) {
			t.Errorf("dry run log lacks %s:\n%s", want, &got.stdout)
		}
	}
	if sent := notifications.take(); sent != "" {
		t.Errorf("dry run sent %q", sent)
	}
	if _, err := os.Stat(stateFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dry run state file: %v", err)
	}

	live := configFor(t, false, stateFile, keyFile, notifications.server.URL)
	code, got = execute(github.server.URL, "run", "--config", live)

	if code != exitSuccess {
		t.Fatalf("live run: exit %d\n%s%s", code, &got.stdout, &got.stderr)
	}
	sent := notifications.take()
	if !strings.Contains(sent, "alice/one") || !strings.Contains(sent, "branch old-feature") ||
		strings.Contains(sent, "fresh-feature") || strings.Contains(sent, "branch main") {
		t.Errorf("live run sent %q", sent)
	}
	if _, err := os.Stat(stateFile); err != nil {
		t.Errorf("live run state file: %v", err)
	}

	code, got = execute(github.server.URL, "run", "--config", live)

	if code != exitSuccess {
		t.Fatalf("second live run: exit %d\n%s", code, &got.stdout)
	}
	if again := notifications.take(); again != "" {
		t.Errorf("second live run sent %q", again)
	}
	if mutations := github.mutations(); len(mutations) != 0 {
		t.Errorf("mutations: %v", mutations)
	}
}

func TestExitCodes(t *testing.T) {
	github := newGitHub(t)
	valid := configFor(t, true, filepath.Join(t.TempDir(), "state.db"), filepath.Join(t.TempDir(), "missing.pem"), github.server.URL)
	unscheduled := writeConfig(t, "forge: {type: github, accounts: [{name: alice, appId: 1, privateKeyFile: x}]}")
	for name, test := range map[string]struct {
		arguments []string
		want      int
	}{
		"no command":             {arguments: nil, want: exitInvalidConfig},
		"unknown command":        {arguments: []string{"delete"}, want: exitInvalidConfig},
		"no config flag":         {arguments: []string{"run"}, want: exitInvalidConfig},
		"unknown flag":           {arguments: []string{"run", "--force"}, want: exitInvalidConfig},
		"listen on run":          {arguments: []string{"run", "--config", valid, "--listen", ":0"}, want: exitInvalidConfig},
		"extra argument":         {arguments: []string{"run", "--config", valid, "now"}, want: exitInvalidConfig},
		"missing config file":    {arguments: []string{"run", "--config", valid + ".none"}, want: exitInvalidConfig},
		"invalid config":         {arguments: []string{"run", "--config", writeConfig(t, "dryRnu: false")}, want: exitInvalidConfig},
		"serve without schedule": {arguments: []string{"serve", "--config", unscheduled}, want: exitInvalidConfig},
		"missing key file":       {arguments: []string{"run", "--config", valid}, want: exitProblems},
		"version":                {arguments: []string{"version"}, want: exitSuccess},
		"help":                   {arguments: []string{"run", "-h"}, want: exitSuccess},
	} {
		t.Run(name, func(t *testing.T) {
			code, got := execute(github.server.URL, test.arguments...)
			if code != test.want {
				t.Errorf("exit %d, want %d\n%s%s", code, test.want, &got.stdout, &got.stderr)
			}
		})
	}
}
