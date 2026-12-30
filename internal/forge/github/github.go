package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	gh "github.com/google/go-github/v94/github"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
	"github.com/aaronkyriesenbach/bookkeeper/internal/forge"
)

const (
	defaultBaseURL          = "https://api.github.com/"
	defaultMaxRateLimitWait = 15 * time.Minute
	defaultRequestTimeout   = time.Minute
)

type Options struct {
	BaseURL          string
	Transport        http.RoundTripper
	MaxRateLimitWait time.Duration
	RequestTimeout   time.Duration
	Sleep            func(context.Context, time.Duration) error
	Now              func() time.Time
}

func (o Options) withDefaults() Options {
	if o.BaseURL == "" {
		o.BaseURL = defaultBaseURL
	}
	o.BaseURL = strings.TrimSuffix(o.BaseURL, "/") + "/"
	if o.Transport == nil {
		o.Transport = http.DefaultTransport
	}
	if o.MaxRateLimitWait == 0 {
		o.MaxRateLimitWait = defaultMaxRateLimitWait
	}
	if o.RequestTimeout == 0 {
		o.RequestTimeout = defaultRequestTimeout
	}
	if o.Sleep == nil {
		o.Sleep = sleepContext
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

func (o Options) deadlined() deadlineTransport {
	return deadlineTransport{base: o.Transport, timeout: o.RequestTimeout}
}

func (o Options) retrying(authenticating http.RoundTripper) *retryTransport {
	return &retryTransport{base: authenticating, sleep: o.Sleep, now: o.Now, maxWait: o.MaxRateLimitWait}
}

type Forge struct {
	client       *gh.Client
	baseURL      *url.URL
	account      string
	capabilities forge.Capabilities
}

var _ forge.Forge = (*Forge)(nil)

func New(ctx context.Context, account config.Account, options Options) (*Forge, error) {
	options = options.withDefaults()
	app, err := ghinstallation.NewAppsTransportKeyFromFile(options.deadlined(), account.AppID, account.PrivateKeyFile)
	if err != nil {
		return nil, fmt.Errorf("account %s: private key: %w", account.Name, err)
	}
	app.BaseURL = strings.TrimSuffix(options.BaseURL, "/")
	asApp, err := newForge(account.Name, options.BaseURL, options.retrying(app))
	if err != nil {
		return nil, err
	}
	installation, err := asApp.installationID(ctx)
	if err != nil {
		return nil, fmt.Errorf("account %s: %w", account.Name, err)
	}
	transport := ghinstallation.NewFromAppsTransport(app, installation)
	if _, err := transport.Token(ctx); err != nil {
		return nil, fmt.Errorf("account %s: authenticate installation: %w", account.Name, err)
	}
	permissions, err := transport.Permissions()
	if err != nil {
		return nil, fmt.Errorf("account %s: installation permissions: %w", account.Name, err)
	}
	connected, err := newForge(account.Name, options.BaseURL, options.retrying(transport))
	if err != nil {
		return nil, err
	}
	connected.capabilities = grantedCapabilities(permissionLevels{
		contents:       permissions.GetContents(),
		pullRequests:   permissions.GetPullRequests(),
		issues:         permissions.GetIssues(),
		administration: permissions.GetAdministration(),
	})
	return connected, nil
}

func newForge(account, baseURL string, transport http.RoundTripper) (*Forge, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("base URL: %w", err)
	}
	client, err := gh.NewClient(
		gh.WithTransport(transport),
		gh.WithURLs(&baseURL, &baseURL),
		gh.WithDisableRateLimitCheck(),
	)
	if err != nil {
		return nil, fmt.Errorf("GitHub client: %w", err)
	}
	return &Forge{client: client, baseURL: parsed, account: account}, nil
}

func (f *Forge) installationID(ctx context.Context) (int64, error) {
	var found *gh.Installation
	err := f.getPages(ctx, "app/installations?per_page=100", func(body []byte) error {
		var page []*gh.Installation
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, installation := range page {
			if strings.EqualFold(installation.GetAccount().GetLogin(), f.account) {
				found = installation
			}
		}
		return nil
	})
	switch {
	case err != nil:
		return 0, fmt.Errorf("list installations: %w", err)
	case found == nil:
		return 0, fmt.Errorf("the app has no installation on %s", f.account)
	case found.SuspendedAt != nil:
		return 0, fmt.Errorf("the app installation on %s is suspended", f.account)
	}
	return found.GetID(), nil
}

func (f *Forge) Repositories(ctx context.Context) ([]forge.Repository, error) {
	var listed []*gh.Repository
	total := 0
	seen := map[int64]bool{}
	err := f.getPages(ctx, "installation/repositories?per_page=100", func(body []byte) error {
		var page gh.ListRepositories
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		if page.TotalCount == nil {
			return errors.New("repository listing has no total count")
		}
		total = *page.TotalCount
		for _, repository := range page.Repositories {
			if !seen[repository.GetID()] {
				seen[repository.GetID()] = true
				listed = append(listed, repository)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	if len(listed) < total {
		return nil, fmt.Errorf("list repositories: got %d of %d", len(listed), total)
	}
	var repositories []forge.Repository
	for _, entry := range listed {
		repository, err := convertListedRepository(entry)
		if err != nil {
			return nil, fmt.Errorf("list repositories: %s: %w", entry.GetFullName(), err)
		}
		repositories = append(repositories, repository)
	}
	return repositories, nil
}

func (f *Forge) getRepository(ctx context.Context, owner, name string) (*gh.Repository, error) {
	var repository gh.Repository
	err := f.getOne(ctx, repositoryPath(owner, name), func(body []byte) error {
		return json.Unmarshal(body, &repository)
	})
	return &repository, err
}

func convertListedRepository(source *gh.Repository) (forge.Repository, error) {
	owner := source.GetOwner().GetLogin()
	if source.ID == nil || owner == "" || source.GetName() == "" || source.GetDefaultBranch() == "" ||
		source.CreatedAt == nil || source.Fork == nil || source.Archived == nil {
		return forge.Repository{}, errors.New("repository answer is incomplete")
	}
	repository := forge.Repository{
		ID:            forge.RepositoryID(strconv.FormatInt(*source.ID, 10)),
		Owner:         owner,
		Name:          source.GetName(),
		Visibility:    forge.Visibility(source.GetVisibility()),
		Fork:          *source.Fork,
		Archived:      *source.Archived,
		DefaultBranch: source.GetDefaultBranch(),
		Topics:        append([]string(nil), source.Topics...),
		CreatedAt:     source.CreatedAt.Time,
		ForkCount:     source.ForksCount,
	}
	switch repository.Visibility {
	case forge.VisibilityPublic, forge.VisibilityPrivate, forge.VisibilityInternal:
	default:
		return forge.Repository{}, fmt.Errorf("unknown visibility %q", repository.Visibility)
	}
	switch kind := source.GetOwner().GetType(); kind {
	case "User":
		repository.Creator = &forge.Actor{Login: owner}
	case "Organization":
	default:
		return forge.Repository{}, fmt.Errorf("unknown owner type %q", kind)
	}
	return repository, nil
}

func convertRepository(source *gh.Repository) (forge.Repository, error) {
	repository, err := convertListedRepository(source)
	if err != nil || !repository.Fork {
		return repository, err
	}
	parent := source.GetParent()
	upstream := forge.Upstream{
		Owner:         parent.GetOwner().GetLogin(),
		Name:          parent.GetName(),
		DefaultBranch: parent.GetDefaultBranch(),
	}
	if upstream.Owner == "" || upstream.Name == "" || upstream.DefaultBranch == "" {
		return forge.Repository{}, errors.New("fork has no readable upstream")
	}
	repository.Upstream = &upstream
	return repository, nil
}
