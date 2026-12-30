package github_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/github"
)

const testRequestTimeout = time.Second

func TestInspectAbandonsAStalledResponse(t *testing.T) {
	tests := []struct {
		name string
		path string
		give response
	}{
		{name: "no headers", path: "/branches", give: response{stall: true}},
		{name: "body stops", path: "/branches", give: response{status: http.StatusOK, body: `[{"name":`, stall: true}},
		{name: "rate limit body stops", path: "/branches", give: response{status: http.StatusForbidden, body: `{"mess`, stall: true}},
		{name: "GraphQL body stops", path: "pullRequests(", give: response{status: http.StatusOK, body: `{"data":`, stall: true}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			w := forkWorld(t)
			options := w.options(&sleeps{})
			options.RequestTimeout = testRequestTimeout
			connected := w.connectWith(options)
			w.intercept = func(key string, _ *http.Request) *response {
				if !strings.Contains(key, test.path) {
					return nil
				}
				return &test.give
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*testRequestTimeout)
			defer cancel()

			_, err := connected.Inspect(ctx, listed(w.fork))

			if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				t.Errorf("Inspect() error = %v, caller context = %v; want the request deadline", err, ctx.Err())
			}
		})
	}
}

func TestNewAbandonsAStalledTokenRequest(t *testing.T) {
	fake := newFakeGitHub(t)
	fake.intercept = func(key string, _ *http.Request) *response {
		if !strings.Contains(key, "/access_tokens") {
			return nil
		}
		return &response{stall: true}
	}
	options := fake.options(&sleeps{})
	options.RequestTimeout = testRequestTimeout
	account := config.Account{Name: "alice", AppID: 1, PrivateKeyFile: privateKeyFile(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*testRequestTimeout)
	defer cancel()

	_, err := github.New(ctx, account, options)

	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Errorf("New() error = %v, caller context = %v; want the request deadline", err, ctx.Err())
	}
}

func TestRequestDeadlineDoesNotCoverRateLimitWaits(t *testing.T) {
	w := forkWorld(t)
	options := w.options(&sleeps{})
	options.RequestTimeout = testRequestTimeout
	options.Sleep = func(context.Context, time.Duration) error {
		time.Sleep(testRequestTimeout + testRequestTimeout/5)
		return nil
	}
	connected := w.connectWith(options)
	w.intercept = limited(1, "/branches", primaryLimit(epoch.Add(time.Minute)))

	if _, err := connected.Inspect(context.Background(), listed(w.fork)); err != nil {
		t.Fatalf("Inspect(): %v", err)
	}
}

func TestRetryAfterARateLimitUsesARenewedToken(t *testing.T) {
	w := forkWorld(t)
	w.firstTokenLifetime = time.Minute + 2*time.Second
	options := w.options(&sleeps{})
	options.Sleep = func(context.Context, time.Duration) error {
		time.Sleep(time.Until(w.tokenExpiry.Add(-time.Minute)) + 100*time.Millisecond)
		return nil
	}
	connected := w.connectWith(options)
	var authorizations []string
	limit := limited(1, "/branches", primaryLimit(epoch.Add(time.Minute)))
	w.intercept = func(key string, request *http.Request) *response {
		if strings.Contains(key, "/branches") && !strings.Contains(key, "/rules/") {
			authorizations = append(authorizations, request.Header.Get("Authorization"))
		}
		return limit(key, request)
	}

	if _, err := connected.Inspect(context.Background(), listed(w.fork)); err != nil {
		t.Fatalf("Inspect(): %v", err)
	}

	want := []string{"token " + installationToken + "-1", "token " + installationToken + "-2"}
	if !slices.Equal(authorizations, want) {
		t.Errorf("authorizations = %q, want %q", authorizations, want)
	}
}

func limited(times int, path string, answer *response) func(string, *http.Request) *response {
	return func(key string, _ *http.Request) *response {
		if times == 0 || !strings.Contains(key, path) {
			return nil
		}
		times--
		return answer
	}
}

func primaryLimit(reset time.Time) *response {
	return &response{
		status: http.StatusForbidden,
		header: map[string]string{
			"X-RateLimit-Remaining": "0",
			"X-RateLimit-Reset":     strconv.FormatInt(reset.Unix(), 10),
		},
		body: `{"message":"API rate limit exceeded"}`,
	}
}

func TestInspectWaitsOutRateLimits(t *testing.T) {
	secondary := &response{
		status: http.StatusForbidden,
		header: map[string]string{"Retry-After": "30"},
		body:   `{"message":"You have exceeded a secondary rate limit."}`,
	}
	tests := []struct {
		name  string
		path  string
		times int
		give  *response
		want  []time.Duration
	}{
		{name: "primary", path: "/branches", times: 1, give: primaryLimit(epoch.Add(2 * time.Minute)), want: []time.Duration{2*time.Minute + time.Second}},
		{name: "primary reset already passed", path: "/branches", times: 1, give: primaryLimit(epoch.Add(-time.Hour)), want: []time.Duration{time.Second}},
		{name: "secondary with Retry-After", path: "/activity", times: 1, give: secondary, want: []time.Duration{30 * time.Second}},
		{
			name: "429 with Retry-After", path: "/activity", times: 1,
			give: &response{status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "5"}},
			want: []time.Duration{5 * time.Second},
		},
		{
			name: "secondary without headers backs off", path: "/issues/events", times: 2,
			give: errorResponse(http.StatusForbidden, "You have exceeded a secondary rate limit."),
			want: []time.Duration{time.Minute, 2 * time.Minute},
		},
		{
			name: "GraphQL rate limit", path: "pullRequests(", times: 1,
			give: &response{
				status: http.StatusOK,
				header: map[string]string{
					"X-RateLimit-Remaining": "0",
					"X-RateLimit-Reset":     strconv.FormatInt(epoch.Add(time.Minute).Unix(), 10),
				},
				body: `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`,
			},
			want: []time.Duration{time.Minute + time.Second},
		},
		{name: "gateway error", path: "/compare/", times: 2, give: errorResponse(http.StatusBadGateway, "Server Error"), want: []time.Duration{time.Second, 2 * time.Second}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			w := forkWorld(t)
			sleeper := &sleeps{}
			connected := w.connect(sleeper)
			w.intercept = limited(test.times, test.path, test.give)

			if _, err := connected.Inspect(context.Background(), listed(w.fork)); err != nil {
				t.Fatalf("Inspect(): %v", err)
			}

			if !slices.Equal(sleeper.durations, test.want) {
				t.Errorf("sleeps = %v, want %v", sleeper.durations, test.want)
			}
		})
	}
}

func TestInspectGivesUpOnRateLimits(t *testing.T) {
	tests := []struct {
		name   string
		give   *response
		sleeps int
	}{
		{name: "reset is too far away", give: primaryLimit(epoch.Add(time.Hour)), sleeps: 0},
		{name: "limit never clears", give: primaryLimit(epoch.Add(time.Second)), sleeps: 4},
		{name: "waits add up past the bound", give: primaryLimit(epoch.Add(6 * time.Minute)), sleeps: 2},
		{name: "server keeps failing", give: errorResponse(http.StatusServiceUnavailable, "Server Error"), sleeps: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			w := forkWorld(t)
			sleeper := &sleeps{}
			connected := w.connect(sleeper)
			w.intercept = limited(-1, "/branches", test.give)

			if _, err := connected.Inspect(context.Background(), listed(w.fork)); err == nil {
				t.Fatal("Inspect() succeeded")
			}

			if len(sleeper.durations) != test.sleeps {
				t.Errorf("sleeps = %v, want %d of them", sleeper.durations, test.sleeps)
			}
		})
	}
}

func TestInspectStopsWaitingWhenCancelled(t *testing.T) {
	w := forkWorld(t)
	connected := w.connect(&sleeps{})
	ctx, cancel := context.WithCancel(context.Background())
	w.intercept = func(key string, _ *http.Request) *response {
		if !strings.Contains(key, "/branches") {
			return nil
		}
		cancel()
		return primaryLimit(epoch.Add(time.Minute))
	}

	_, err := connected.Inspect(ctx, listed(w.fork))

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Inspect() error = %v, want %v", err, context.Canceled)
	}
}
