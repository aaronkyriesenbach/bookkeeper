package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxAttempts            = 5
	maxServerErrorAttempts = 3
	serverErrorBackoff     = time.Second
	secondaryLimitBackoff  = time.Minute
	graphQLRateLimitedType = "RATE_LIMITED"
)

type deadlineTransport struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (t deadlineTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(request.Context(), t.timeout)
	response, err := t.base.RoundTrip(request.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	response.Body = cancelOnClose{ReadCloser: response.Body, cancel: cancel}
	return response, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	defer c.cancel()
	return c.ReadCloser.Close()
}

type retryTransport struct {
	base    http.RoundTripper
	sleep   func(context.Context, time.Duration) error
	now     func() time.Time
	maxWait time.Duration
}

func (t *retryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	var waited time.Duration
	for attempt := 1; ; attempt++ {
		response, err := t.base.RoundTrip(request)
		if err != nil {
			return nil, err
		}
		wait, retry, err := t.retryDelay(request, response, attempt)
		if err != nil {
			return nil, errors.Join(err, response.Body.Close())
		}
		replayable := request.Body == nil || request.GetBody != nil
		if !retry || !replayable || attempt == maxAttempts || waited+wait > t.maxWait {
			return response, nil
		}
		if err := response.Body.Close(); err != nil {
			return nil, err
		}
		if err := t.sleep(ctx, wait); err != nil {
			return nil, err
		}
		waited += wait
		request = request.Clone(ctx)
		if request.GetBody != nil {
			if request.Body, err = request.GetBody(); err != nil {
				return nil, err
			}
		}
	}
}

func (t *retryTransport) retryDelay(request *http.Request, response *http.Response, attempt int) (time.Duration, bool, error) {
	switch response.StatusCode {
	case http.StatusForbidden, http.StatusTooManyRequests:
		body, err := bufferBody(response)
		if err != nil {
			return 0, false, err
		}
		limited := response.StatusCode == http.StatusTooManyRequests ||
			response.Header.Get("Retry-After") != "" ||
			response.Header.Get("X-RateLimit-Remaining") == "0" ||
			strings.Contains(strings.ToLower(string(body)), "secondary rate limit")
		if !limited {
			return 0, false, nil
		}
		wait, retry := t.rateLimitDelay(response.Header, attempt)
		return wait, retry, nil
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		retry := request.Method == http.MethodGet && attempt < maxServerErrorAttempts
		return time.Duration(attempt) * serverErrorBackoff, retry, nil
	case http.StatusOK:
		if !strings.HasSuffix(request.URL.Path, "/graphql") {
			return 0, false, nil
		}
		body, err := bufferBody(response)
		if err != nil {
			return 0, false, err
		}
		if !graphQLRateLimited(body) {
			return 0, false, nil
		}
		wait, retry := t.rateLimitDelay(response.Header, attempt)
		return wait, retry, nil
	}
	return 0, false, nil
}

func (t *retryTransport) rateLimitDelay(header http.Header, attempt int) (time.Duration, bool) {
	if after := header.Get("Retry-After"); after != "" {
		seconds, err := strconv.Atoi(after)
		return time.Duration(seconds) * time.Second, err == nil && seconds >= 0
	}
	if header.Get("X-RateLimit-Remaining") == "0" {
		reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
		return max(time.Unix(reset, 0).Sub(t.now()), 0) + time.Second, err == nil
	}
	return secondaryLimitBackoff << (attempt - 1), true
}

func bufferBody(response *http.Response) ([]byte, error) {
	body, err := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); err == nil {
		err = closeErr
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	return body, err
}

func graphQLRateLimited(body []byte) bool {
	var answer struct {
		Errors []graphQLError `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return false
	}
	return slices.ContainsFunc(answer.Errors, func(e graphQLError) bool { return e.Type == graphQLRateLimitedType })
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
