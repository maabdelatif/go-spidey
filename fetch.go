package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	maxTries       = 6
	requestTimeout = 30 * time.Second
	maxRetryAfter  = time.Minute
	maxBodySize    = 10 << 20
)

// Page is a fetched HTML page.
type Page struct {
	URL         *url.URL // after redirects
	ContentType string
	Body        []byte
}

// Fetcher GETs pages, retrying transient failures.
type Fetcher struct {
	client  *http.Client
	backoff time.Duration // longest wait before the first retry; doubles each time
}

// NewFetcher returns a Fetcher that keeps up to conns connections to the site alive.
func NewFetcher(conns int) *Fetcher {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 0 // no limit
	transport.MaxIdleConnsPerHost = conns
	return &Fetcher{
		client:  &http.Client{Transport: transport, Timeout: requestTimeout},
		backoff: time.Second,
	}
}

// transientError is a failure worth retrying, no sooner than after.
type transientError struct {
	err   error
	after time.Duration
}

func (e *transientError) Error() string { return e.err.Error() }
func (e *transientError) Unwrap() error { return e.err }

// Fetch GETs url. Network errors, 429 and 5xx responses are retried up to
// maxTries attempts, with exponential backoff and full jitter, or later if the
// server's Retry-After says so.
func (f *Fetcher) Fetch(ctx context.Context, url string) (*Page, error) {
	for attempt := 0; ; attempt++ {
		page, err := f.get(ctx, url)
		var transient *transientError
		if !errors.As(err, &transient) || ctx.Err() != nil {
			return page, err
		}
		if attempt == maxTries-1 {
			return nil, fmt.Errorf("gave up after %d attempts: %w", maxTries, err)
		}
		wait := max(transient.after, rand.N(f.backoff<<attempt))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (f *Fetcher) get(ctx context.Context, url string) (*Page, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "go-spidey")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, &transientError{err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status %s", resp.Status)
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return nil, &transientError{err: err, after: retryAfter(resp.Header.Get("Retry-After"))}
		}
		return nil, err
	}
	contentType := resp.Header.Get("Content-Type")
	if mediaType, _, _ := mime.ParseMediaType(contentType); mediaType != "text/html" && mediaType != "application/xhtml+xml" {
		return nil, fmt.Errorf("not an HTML page: %q", contentType)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize+1))
	if err != nil {
		return nil, &transientError{err: fmt.Errorf("reading body: %w", err)}
	}
	if len(body) > maxBodySize {
		return nil, fmt.Errorf("page is larger than %d bytes", maxBodySize)
	}
	return &Page{URL: resp.Request.URL, ContentType: contentType, Body: body}, nil
}

// retryAfter parses a Retry-After header (seconds or a date), capped at
// maxRetryAfter. It returns 0 if there is none.
func retryAfter(header string) time.Duration {
	var wait time.Duration
	if seconds, err := strconv.Atoi(header); err == nil {
		wait = time.Duration(min(seconds, int(maxRetryAfter/time.Second))) * time.Second
	} else if at, err := http.ParseTime(header); err == nil {
		wait = time.Until(at)
	}
	return min(max(wait, 0), maxRetryAfter)
}
