package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
)

const (
	requestTimeout    = 30 * time.Second
	digestTitle       = "bookkeeper"
	maxDiscardedBytes = 1 << 16
)

type Client struct {
	http          *http.Client
	endpoint      string
	tag           string
	urls          []string
	maxBodyLength int
	location      *time.Location
}

type notification struct {
	URLs   []string `json:"urls,omitempty"`
	Tag    string   `json:"tag,omitempty"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Type   string   `json:"type"`
	Format string   `json:"format"`
}

func NewClient(settings config.Apprise, location *time.Location) (*Client, error) {
	base, err := url.Parse(settings.URL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, errors.New("apprise url must be an absolute http or https URL")
	}
	if (settings.Key == "") == (len(settings.URLs) == 0) {
		return nil, errors.New("apprise needs exactly one of key and urls")
	}
	if settings.MaxBodyLength < 1 {
		return nil, errors.New("apprise maxBodyLength must be positive")
	}
	client := &Client{
		http: &http.Client{
			Timeout:       requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		maxBodyLength: settings.MaxBodyLength,
		location:      location,
	}
	if settings.Key != "" {
		client.endpoint = base.JoinPath("notify", url.PathEscape(settings.Key)).String()
		client.tag = settings.Tag
	} else {
		client.endpoint = base.JoinPath("notify").String()
		client.urls = slices.Clone(settings.URLs)
	}
	return client, nil
}

func (c *Client) Send(ctx context.Context, digest Digest) ([]ID, error) {
	messages := split(sections(digest, c.location), c.maxBodyLength)
	undelivered := map[ID]bool{}
	var failures []error
	for index, message := range messages {
		title := digestTitle
		if len(messages) > 1 {
			title = fmt.Sprintf("%s (%d/%d)", digestTitle, index+1, len(messages))
		}
		if err := c.post(ctx, title, message.body); err != nil {
			failures = append(failures, fmt.Errorf("message %d of %d: %w", index+1, len(messages), err))
			for _, id := range message.ids {
				undelivered[id] = true
			}
		}
	}
	var delivered []ID
	listed := map[ID]bool{}
	for _, message := range messages {
		for _, id := range message.ids {
			if !undelivered[id] && !listed[id] {
				delivered = append(delivered, id)
				listed[id] = true
			}
		}
	}
	return delivered, errors.Join(failures...)
}

func (c *Client) post(ctx context.Context, title, body string) error {
	payload, err := json.Marshal(notification{
		URLs:   c.urls,
		Tag:    c.tag,
		Title:  title,
		Body:   body,
		Type:   "info",
		Format: "text",
	})
	if err != nil {
		return fmt.Errorf("encode apprise notification: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return errors.New("build apprise request")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		if requestError, ok := errors.AsType[*url.Error](err); ok {
			err = requestError.Err
		}
		return fmt.Errorf("apprise request failed: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("apprise returned status %d", response.StatusCode)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxDiscardedBytes))
	return nil
}
