package server_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
	"github.com/aaronkyriesenbach/bookkeeper/internal/server"
)

var epoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(duration time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(duration)
}

func (c *clock) sleep(ctx context.Context, duration time.Duration) error {
	c.advance(duration)
	return ctx.Err()
}

func options(t *testing.T, run func(context.Context)) (server.Options, *clock) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := schedule.Parse("0 * * * *", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	fake := &clock{now: epoch.Add(30 * time.Minute)}
	return server.Options{
		Listener: listener,
		Schedule: parsed,
		Run:      run,
		Log:      slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Now:      fake.read,
		Sleep:    fake.sleep,
	}, fake
}

func TestRunsAreOnScheduleAndNeverOverlap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var starts []time.Time
	var running, overlaps int
	var mu sync.Mutex
	var fake *clock
	settings, fake := options(t, func(context.Context) {
		mu.Lock()
		if running++; running > 1 {
			overlaps++
		}
		starts = append(starts, fake.read())
		count := len(starts)
		mu.Unlock()
		if count == 2 {
			fake.advance(150 * time.Minute)
		}
		mu.Lock()
		running--
		mu.Unlock()
		if count == 3 {
			cancel()
		}
	})

	if err := server.Serve(ctx, settings); err != nil {
		t.Fatal(err)
	}

	want := []time.Time{epoch.Add(time.Hour), epoch.Add(2 * time.Hour), epoch.Add(5 * time.Hour)}
	if !slices.EqualFunc(starts, want, time.Time.Equal) || overlaps != 0 {
		t.Errorf("starts %v, overlaps %d", starts, overlaps)
	}
}

func TestHealthAnswersDuringARunAndShutdownWaitsForIt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	release := make(chan struct{})
	finished := false
	settings, _ := options(t, func(run context.Context) {
		close(started)
		<-run.Done()
		<-release
		finished = true
	})
	address := settings.Listener.Addr().String()
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, settings) }()
	<-started

	expectHealthy(t, address)
	cancel()
	select {
	case err := <-served:
		t.Fatalf("returned during a run: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	expectHealthy(t, address)
	close(release)
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if !finished {
		t.Error("the run did not finish")
	}
	fresh := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	if response, err := fresh.Get("http://" + address + server.HealthPath); err == nil {
		t.Errorf("still answering: %s", response.Status)
	}
}

func expectHealthy(t *testing.T, address string) {
	t.Helper()
	response, err := http.Get("http://" + address + server.HealthPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Errorf("status %d", response.StatusCode)
	}
}

func TestShutdownWhileWaitingStartsNoRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	settings, _ := options(t, func(context.Context) { t.Error("ran") })
	settings.Now = func() time.Time { return epoch.Add(30 * time.Minute) }
	settings.Sleep = nil
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, settings) }()
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop")
	}
}
