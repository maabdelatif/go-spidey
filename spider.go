package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"sync"
)

const defaultCrawlers = 10

var (
	defaultParsers = runtime.GOMAXPROCS(0)

	errOffSite = errors.New("redirected off the site")
)

// Spider crawls one website with a pool of crawlers (I/O bound) and a pool of
// parsers (CPU bound).
type Spider struct {
	Crawlers int
	Parsers  int
	Fetcher  *Fetcher

	// OnPage and OnError are called once per URL, never concurrently.
	OnPage  func(url string)
	OnError func(url string, err error)
}

// result is the outcome of one URL. Every URL handed to a crawler produces
// exactly one, whether it was parsed or failed on the way.
type result struct {
	url   string
	final *url.URL // after redirects; nil if the fetch failed
	links []*url.URL
	err   error
}

// fetched is a page on its way from a crawler to a parser.
type fetched struct {
	url  string
	page *Page
}

// Crawl visits every page reachable from seed that is in its scope. It returns
// an error if the seed itself cannot be crawled or ctx is cancelled; failures
// of other pages only go to OnError.
func (s *Spider) Crawl(ctx context.Context, seed *url.URL) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // runs before wg.Wait, and releases idle workers

	urls := make(chan string)
	pages := make(chan fetched)
	results := make(chan result)
	for range s.Crawlers {
		wg.Go(func() { s.crawl(ctx, urls, pages, results) })
	}
	for range s.Parsers {
		wg.Go(func() { parse(ctx, pages, results) })
	}

	// This goroutine alone owns the state below, so it needs no locks. It is
	// always ready to receive a result, so the unbuffered channels cannot
	// deadlock, and they limit how many page bodies are held in memory.
	seedURL := normalise(seed).String()
	scope := newScope(seed)
	visited := map[string]bool{seedURL: true}
	backlog := []string{seedURL}
	unfinished := 1 // URLs in the backlog or with a worker

	for unfinished > 0 {
		var out chan<- string // nil, so never selected, when the backlog is empty
		var next string
		if len(backlog) > 0 {
			out, next = urls, backlog[0]
		}
		select {
		case <-ctx.Done():
			return ctx.Err()

		case out <- next:
			backlog = backlog[1:]

		case r := <-results:
			unfinished--
			if r.err == nil && !scope.contains(r.final) {
				if r.url == seedURL {
					// e.g. bbc.co.uk redirecting to bbc.com
					scope.addHost(r.final.Host)
				} else {
					r.err = fmt.Errorf("%w to %s", errOffSite, r.final)
				}
			}
			if r.err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if r.url == seedURL {
					return fmt.Errorf("%s: %w", r.url, r.err)
				}
				s.OnError(r.url, r.err)
				continue
			}
			s.OnPage(r.url)
			visited[r.final.String()] = true
			for _, link := range r.links {
				key := link.String()
				if visited[key] || !scope.contains(link) {
					continue
				}
				visited[key] = true
				backlog = append(backlog, key)
				unfinished++
			}
		}
	}
	return nil
}

// crawl is a worker that fetches urls and hands the pages to the parsers.
func (s *Spider) crawl(ctx context.Context, urls <-chan string, pages chan<- fetched, results chan<- result) {
	for {
		select {
		case <-ctx.Done():
			return
		case u := <-urls:
			page, err := s.Fetcher.Fetch(ctx, u)
			if err != nil {
				send(ctx, results, result{url: u, err: err})
			} else {
				send(ctx, pages, fetched{u, page})
			}
		}
	}
}

// parse is a worker that extracts the links from pages.
func parse(ctx context.Context, pages <-chan fetched, results chan<- result) {
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-pages:
			links, err := extractLinks(f.page)
			send(ctx, results, result{url: f.url, final: normalise(f.page.URL), links: links, err: err})
		}
	}
}

// send delivers v unless the crawl has been stopped.
func send[T any](ctx context.Context, ch chan<- T, v T) {
	select {
	case <-ctx.Done():
	case ch <- v:
	}
}
