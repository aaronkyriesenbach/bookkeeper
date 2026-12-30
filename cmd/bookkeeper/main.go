package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge/github"
	"github.com/aaronkyriesenbach/bookkeeper/internal/notify"
	"github.com/aaronkyriesenbach/bookkeeper/internal/runner"
	"github.com/aaronkyriesenbach/bookkeeper/internal/schedule"
	"github.com/aaronkyriesenbach/bookkeeper/internal/server"
	"github.com/aaronkyriesenbach/bookkeeper/internal/store"
)

var version = "dev"

const (
	exitSuccess       = 0
	exitProblems      = 1
	exitInvalidConfig = 2
)

const (
	defaultListenAddress = ":8080"
	usage                = `usage:
  bookkeeper run --config FILE
  bookkeeper serve --config FILE [--listen ADDRESS]
  bookkeeper version
`
)

type app struct {
	stdout        io.Writer
	stderr        io.Writer
	githubBaseURL string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	code := app{stdout: os.Stdout, stderr: os.Stderr}.execute(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

func (a app) execute(ctx context.Context, arguments []string) int {
	if len(arguments) == 0 {
		return a.invalid(usage)
	}
	command := arguments[0]
	switch command {
	case "version":
		if _, err := fmt.Fprintln(a.stdout, "bookkeeper "+version); err != nil {
			return exitProblems
		}
		return exitSuccess
	case "run", "serve":
	default:
		return a.invalid(usage)
	}

	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(a.stderr)
	configPath := flags.String("config", "", "path to the configuration file")
	listen := defaultListenAddress
	if command == "serve" {
		flags.StringVar(&listen, "listen", defaultListenAddress, "address of the health endpoint")
	}
	switch err := flags.Parse(arguments[1:]); {
	case errors.Is(err, flag.ErrHelp):
		return exitSuccess
	case err != nil:
		return exitInvalidConfig
	case *configPath == "" || flags.NArg() > 0:
		return a.invalid(usage)
	}

	prepared, err := a.prepare(*configPath)
	if err != nil {
		return a.invalid(err.Error() + "\n")
	}
	if command == "run" {
		return runOnce(ctx, prepared)
	}
	if prepared.Schedule == nil {
		return a.invalid("serve needs schedule to be set\n")
	}
	return serve(ctx, prepared, listen)
}

func (a app) invalid(message string) int {
	if _, err := io.WriteString(a.stderr, message); err != nil {
		return exitProblems
	}
	return exitInvalidConfig
}

func (a app) prepare(configPath string) (runner.Runner, error) {
	loaded, err := config.Load(configPath)
	if err != nil {
		return runner.Runner{}, err
	}
	location, err := time.LoadLocation(loaded.Timezone)
	if err != nil {
		return runner.Runner{}, fmt.Errorf("invalid config: timezone: %w", err)
	}
	prepared := runner.Runner{
		Config:   loaded,
		Accounts: a.accounts(loaded.Forge.Accounts),
		Now:      time.Now,
		Log:      slog.New(slog.NewJSONHandler(a.stdout, nil)),
	}
	if loaded.Schedule != "" {
		if prepared.Schedule, err = schedule.Parse(loaded.Schedule, location); err != nil {
			return runner.Runner{}, fmt.Errorf("invalid config: %w", err)
		}
	}
	if !loaded.DryRun {
		notifier, err := notify.NewClient(*loaded.Apprise, location)
		if err != nil {
			return runner.Runner{}, fmt.Errorf("invalid config: %w", err)
		}
		prepared.Notifier = notifier
	}
	return prepared, nil
}

func (a app) accounts(configured []config.Account) []runner.Account {
	var accounts []runner.Account
	for _, account := range configured {
		accounts = append(accounts, runner.Account{
			Name: account.Name,
			Connect: func(ctx context.Context) (forge.Forge, error) {
				connected, err := github.New(ctx, account, github.Options{BaseURL: a.githubBaseURL})
				if err != nil {
					return nil, err
				}
				return connected, nil
			},
		})
	}
	return accounts
}

func runOnce(ctx context.Context, prepared runner.Runner) int {
	result, err := prepared.Run(ctx)
	if err != nil {
		prepared.Log.Error("run failed", "error", err.Error())
		return exitProblems
	}
	if result.Failed {
		return exitProblems
	}
	return exitSuccess
}

func serve(ctx context.Context, prepared runner.Runner, listen string) int {
	fail := func(message string, err error) int {
		prepared.Log.Error(message, "error", err.Error())
		return exitProblems
	}
	if err := checkState(prepared.Config); err != nil {
		return fail("cannot use the state file", err)
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return fail("cannot listen", err)
	}
	err = server.Serve(ctx, server.Options{
		Listener: listener,
		Schedule: prepared.Schedule,
		Run:      func(ctx context.Context) { runOnce(ctx, prepared) },
		Log:      prepared.Log,
	})
	if err != nil {
		return fail("server stopped", err)
	}
	prepared.Log.Info("shut down")
	return exitSuccess
}

func checkState(settings config.Config) error {
	open := store.Open
	if settings.DryRun {
		open = store.OpenReadOnly
	}
	state, err := open(settings.StateFile)
	if err != nil {
		return err
	}
	return state.Close()
}
