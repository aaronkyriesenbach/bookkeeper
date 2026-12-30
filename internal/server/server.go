package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
)

const HealthPath = "/healthz"

const (
	maxSleep          = time.Minute
	readHeaderTimeout = 5 * time.Second
	shutdownTimeout   = 5 * time.Second
)

type Options struct {
	Listener net.Listener
	Schedule *schedule.Schedule
	Run      func(ctx context.Context)
	Log      *slog.Logger
	Now      func() time.Time
	Sleep    func(ctx context.Context, duration time.Duration) error
}

func Serve(ctx context.Context, options Options) error {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Sleep == nil {
		options.Sleep = sleep
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	health := http.NewServeMux()
	health.HandleFunc("GET "+HealthPath, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	server := &http.Server{Handler: health, ReadHeaderTimeout: readHeaderTimeout}
	stopped := make(chan error, 1)
	go func() {
		err := server.Serve(options.Listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		stopped <- err
		cancel()
	}()
	options.Log.Info("listening", "address", options.Listener.Addr().String())

	scheduleErr := runOnSchedule(ctx, options)

	bounded, stop := context.WithTimeout(context.Background(), shutdownTimeout)
	defer stop()
	shutdownErr := server.Shutdown(bounded)
	return errors.Join(scheduleErr, shutdownErr, <-stopped)
}

func runOnSchedule(ctx context.Context, options Options) error {
	for {
		next, ok := options.Schedule.Next(options.Now())
		if !ok {
			return errors.New("the schedule has no further run")
		}
		options.Log.Info("waiting for the next run", "at", next)
		for wait := next.Sub(options.Now()); wait > 0; wait = next.Sub(options.Now()) {
			if options.Sleep(ctx, min(wait, maxSleep)) != nil {
				break
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		options.Run(ctx)
	}
}

func sleep(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
