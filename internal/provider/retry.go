package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// RetryConfig controls exponential backoff for transient upstream failures.
type RetryConfig struct {
	MaxRetries int
	BaseDelay  time.Duration
	MaxDelay   time.Duration
}

// DefaultRetryConfig returns conservative retry settings for music platform APIs.
func DefaultRetryConfig() RetryConfig {
	return RetryConfig{
		MaxRetries: 2,
		BaseDelay:  250 * time.Millisecond,
		MaxDelay:   2 * time.Second,
	}
}

// DoWithRetry executes an HTTP request with retries on 429 Too Many Requests and
// (for idempotent requests) transient 5xx responses, honoring Retry-After and ctx.
func DoWithRetry(ctx context.Context, client *http.Client, buildReq func() (*http.Request, error), retryOn5xx bool, cfg RetryConfig) (*http.Response, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = 200 * time.Millisecond
	}
	if cfg.MaxDelay <= 0 {
		cfg.MaxDelay = 2 * time.Second
	}

	for attempt := 0; ; attempt++ {
		req, err := buildReq()
		if err != nil {
			return nil, err
		}

		resp, err := client.Do(req)
		if err != nil {
			if attempt >= cfg.MaxRetries || ctx.Err() != nil {
				return nil, err
			}
			if waitErr := sleepWithContext(ctx, backoffDelay(attempt, cfg, "")); waitErr != nil {
				return nil, waitErr
			}
			continue
		}

		shouldRetry := resp.StatusCode == http.StatusTooManyRequests ||
			(retryOn5xx && isTransient5xx(resp.StatusCode))
		if !shouldRetry || attempt >= cfg.MaxRetries {
			return resp, nil
		}

		retryAfter := resp.Header.Get("Retry-After")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		delay := backoffDelay(attempt, cfg, retryAfter)
		if waitErr := sleepWithContext(ctx, delay); waitErr != nil {
			return nil, fmt.Errorf("retry aborted: %w", waitErr)
		}
	}
}

func isTransient5xx(status int) bool {
	return status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable ||
		status == http.StatusGatewayTimeout
}

func backoffDelay(attempt int, cfg RetryConfig, retryAfter string) time.Duration {
	if retryAfter != "" {
		if secs, err := strconv.Atoi(retryAfter); err == nil && secs > 0 {
			d := time.Duration(secs) * time.Second
			if d > cfg.MaxDelay {
				return cfg.MaxDelay
			}
			return d
		}
	}
	d := cfg.BaseDelay << attempt
	if d > cfg.MaxDelay || d <= 0 {
		return cfg.MaxDelay
	}
	return d
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
