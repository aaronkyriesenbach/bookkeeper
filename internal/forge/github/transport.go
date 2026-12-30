package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxAttempts             = 5
	maxServerErrorAttempts  = 3
	maxNetworkErrorAttempts = 3
	serverErrorBackoff      = time.Second
	networkErrorBackoff     = time.Second
	secondaryLimitBackoff   = time.Minute
	graphQLRateLimitedType  = "RATE_LIMITED"
	serverClosedIdleMessage = "http: server closed idle connection"
)

type graphQLQueryKey struct{}

func isRead(request *http.Request) bool {
	return request.Method == http.MethodGet || request.Context().Value(graphQLQueryKey{}) != nil
}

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
	if !isRead(request) {
		return t.base.RoundTrip(request)
	}
	ctx := request.Context()
	var waited time.Duration
	networkErrors := 0
	for attempt := 1; ; attempt++ {
		response, body, err := t.exchange(request)
		var wait time.Duration
		var retry bool
		switch {
		case err == nil:
			wait, retry = t.retryDelay(request, response, body, attempt)
		case ctx.Err() == nil && transientNetworkError(err):
			networkErrors++
			wait, retry = time.Duration(networkErrors)*networkErrorBackoff, networkErrors < maxNetworkErrorAttempts
		}
		replayable := request.Body == nil || request.GetBody != nil
		if !retry || !replayable || attempt == maxAttempts || waited+wait > t.maxWait {
			return response, err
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

func (t *retryTransport) exchange(request *http.Request) (*http.Response, []byte, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil {
		return nil, nil, err
	}
	body, err := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	return response, body, nil
}

func transientNetworkError(err error) bool {
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(err.Error(), serverClosedIdleMessage) {
		return true
	}
	networkError, ok := errors.AsType[net.Error](err)
	return ok && networkError.Timeout()
}

func (t *retryTransport) retryDelay(
	request *http.Request,
	response *http.Response,
	body []byte,
	attempt int,
) (time.Duration, bool) {
	switch response.StatusCode {
	case http.StatusForbidden, http.StatusTooManyRequests:
		limited := response.StatusCode == http.StatusTooManyRequests ||
			response.Header.Get("Retry-After") != "" ||
			response.Header.Get("X-RateLimit-Remaining") == "0" ||
			strings.Contains(strings.ToLower(string(body)), "secondary rate limit")
		if !limited {
			return 0, false
		}
		return t.rateLimitDelay(response.Header, attempt)
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		retry := request.Method == http.MethodGet && attempt < maxServerErrorAttempts
		return time.Duration(attempt) * serverErrorBackoff, retry
	case http.StatusOK:
		if !strings.HasSuffix(request.URL.Path, "/graphql") || !graphQLRateLimited(body) {
			return 0, false
		}
		return t.rateLimitDelay(response.Header, attempt)
	}
	return 0, false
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
