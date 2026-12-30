package github_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

type flaky struct {
	match string
	times int
	fail  func() (*http.Response, error)
	seen  int
}

func (f *flaky) RoundTrip(request *http.Request) (*http.Response, error) {
	key := request.Method + " " + request.URL.RequestURI()
	if f.match != "" && strings.Contains(key, f.match) {
		f.seen++
		if f.times < 0 || f.seen <= f.times {
			return f.fail()
		}
	}
	return http.DefaultTransport.RoundTrip(request)
}

type brokenBody struct{ err error }

func (b brokenBody) Read([]byte) (int, error) { return 0, b.err }

func (b brokenBody) Close() error { return nil }

func transientFailures() map[string]func() (*http.Response, error) {
	fails := func(err error) func() (*http.Response, error) {
		return func() (*http.Response, error) { return nil, err }
	}
	return map[string]func() (*http.Response, error){
		"connection reset": fails(&net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}),
		"EOF":              fails(io.EOF),
		"unexpected EOF":   fails(io.ErrUnexpectedEOF),
		"timeout":          fails(&net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded}),
		"reset in the body": func() (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       brokenBody{err: os.NewSyscallError("read", syscall.ECONNRESET)},
			}, nil
		},
	}
}

func connectFlaky(w world, sleeper *sleeps, transport *flaky) func() (forge.Snapshot, error) {
	options := w.options(sleeper)
	options.Transport = transport
	connected := w.connectWith(options)
	return func() (forge.Snapshot, error) { return connected.Inspect(context.Background(), listed(w.fork)) }
}

func TestReadsAreRetriedAfterTransientNetworkErrors(t *testing.T) {
	for name, fail := range transientFailures() {
		t.Run(name, func(t *testing.T) {
			for _, match := range []string{"/branches", "/graphql"} {
				w := forkWorld(t)
				sleeper := &sleeps{}
				transport := &flaky{times: 2, fail: fail}
				inspect := connectFlaky(w, sleeper, transport)
				transport.match = match

				got, err := inspect()
				if err != nil {
					t.Fatalf("%s: Inspect(): %v", match, err)
				}

				if !reflect.DeepEqual(withoutRevision(t, got), forkSnapshot()) {
					t.Errorf("%s: snapshot = %+v", match, got)
				}
				if want := []time.Duration{time.Second, 2 * time.Second}; !slices.Equal(sleeper.durations, want) {
					t.Errorf("%s: sleeps = %v, want %v", match, sleeper.durations, want)
				}
			}
		})
	}
}

func TestReadsFailClosedWhenTheNetworkKeepsFailing(t *testing.T) {
	for name, fail := range transientFailures() {
		t.Run(name, func(t *testing.T) {
			for _, match := range []string{"/branches", "/graphql"} {
				w := forkWorld(t)
				sleeper := &sleeps{}
				transport := &flaky{times: -1, fail: fail}
				inspect := connectFlaky(w, sleeper, transport)
				transport.match = match

				got, err := inspect()

				if err == nil || !reflect.DeepEqual(got, forge.Snapshot{}) {
					t.Errorf("%s: Inspect() = %+v, %v; want an error", match, got, err)
				}
				if transport.seen != 3 || len(sleeper.durations) != 2 {
					t.Errorf("%s: attempts = %d, sleeps = %v", match, transport.seen, sleeper.durations)
				}
			}
		})
	}
}

func TestOtherNetworkErrorsAreNotRetried(t *testing.T) {
	w := forkWorld(t)
	sleeper := &sleeps{}
	refused := errors.New("certificate is not trusted")
	transport := &flaky{times: -1, fail: func() (*http.Response, error) { return nil, refused }}
	inspect := connectFlaky(w, sleeper, transport)
	transport.match = "/branches"

	_, err := inspect()

	if !errors.Is(err, refused) || transport.seen != 1 || len(sleeper.durations) != 0 {
		t.Errorf("error = %v, attempts = %d, sleeps = %v", err, transport.seen, sleeper.durations)
	}
}

func TestReadsSurviveADroppedConnection(t *testing.T) {
	drops := map[string]response{
		"closed before a response": {abort: true},
		"reset before a response":  {reset: true},
		"closed in the body":       {status: http.StatusOK, body: `[{"name":`, abort: true},
	}
	for name, drop := range drops {
		t.Run(name, func(t *testing.T) {
			w := forkWorld(t)
			options := w.options(&sleeps{})
			options.Transport = &http.Transport{DisableKeepAlives: true}
			connected := w.connectWith(options)
			w.intercept = limited(1, "/branches", &drop)

			if _, err := connected.Inspect(context.Background(), listed(w.fork)); err != nil {
				t.Fatalf("Inspect(): %v", err)
			}
		})
	}
}
