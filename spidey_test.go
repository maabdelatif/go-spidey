package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestParseSeed(t *testing.T) {
	if _, err := parseSeed("https://peter.parker"); err != nil {
		t.Error(err)
	}
	for _, raw := range []string{"", "peter.parker", "ftp://peter.parker", "https://", "https://:80", "http://%zz"} {
		if _, err := parseSeed(raw); err == nil {
			t.Errorf("parseSeed(%q) succeeded, want an error", raw)
		}
	}
}

func TestScope(t *testing.T) {
	tests := []struct {
		seed, url string
		want      bool
	}{
		{"https://amazing.spiderman", "https://amazing.spiderman/", true},
		{"https://amazing.spiderman", "http://amazing.spiderman/a", true},
		{"https://amazing.spiderman", "https://www.amazing.spiderman/a", true},
		{"http://www.amazing.spiderman", "https://amazing.spiderman/a", true},
		{"https://amazing.spiderman", "https://AMAZING.spiderman/a", true},
		{"https://amazing.spiderman", "https://oscorp.com/", false},
		{"https://amazing.spiderman", "https://amazing.spiderman.oscorp.com/", false},
		{"https://amazing.spiderman", "https://blog.amazing.spiderman/", false},
		{"https://amazing.spiderman", "ftp://amazing.spiderman/a", false},
		{"https://daily.bugle/news", "https://daily.bugle/news", true},
		{"https://daily.bugle/news/", "https://daily.bugle/news", true},
		{"https://daily.bugle/news", "https://www.daily.bugle/news/today", true},
		{"https://daily.bugle/news", "https://daily.bugle/newsletter", false},
		{"https://daily.bugle/news", "https://daily.bugle/", false},
	}
	for _, tt := range tests {
		if got := newScope(mustParse(t, tt.seed)).contains(mustParse(t, tt.url)); got != tt.want {
			t.Errorf("scope of %s contains %s = %v, want %v", tt.seed, tt.url, got, tt.want)
		}
	}
}

func TestExtractLinks(t *testing.T) {
	tests := []struct {
		name, base, body string
		want             []string
	}{
		{"as in the Python version", "https://peter.parker",
			`<html><a href="https://wall.crawler"/><a src="https://www.eddie.brock"></a>
			 <a href="https://www.web.head"></a><a href="/relative/path"/>
			 <a href="another/relative/path"/><a href="../unexpected/path/"/></html>`,
			[]string{"https://wall.crawler/", "https://www.web.head/", "https://peter.parker/relative/path",
				"https://peter.parker/another/relative/path", "https://peter.parker/unexpected/path/"}},
		{"relative to the page", "https://peter.parker/a/b",
			`<a href="c">x</a><a href="../d">x</a><a href="?p=2">x</a><a href="//web.head/e">x</a>`,
			[]string{"https://peter.parker/a/c", "https://peter.parker/d", "https://peter.parker/a/b?p=2", "https://web.head/e"}},
		{"fragments, spaces and entities", "https://peter.parker/",
			`<A HREF=" /a#top ">x</A><a href="/b?x=1&amp;y=2">x</a>`,
			[]string{"https://peter.parker/a", "https://peter.parker/b?x=1&y=2"}},
		{"unusable links", "https://peter.parker/",
			`<a href="mailto:mj@peter.parker">x</a><a href="javascript:void(0)">x</a><a href="http://%zz">x</a><a href="/ok">x</a>`,
			[]string{"https://peter.parker/ok"}},
		{"commented out", "https://peter.parker/", `<!-- <a href="/a">x</a> -->`, nil},
		{"no links", "https://peter.parker/", `<p>none</p>`, nil},
		{"empty", "https://peter.parker/", ``, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			links, err := extractLinks(&Page{URL: mustParse(t, tt.base), ContentType: "text/html", Body: []byte(tt.body)})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, link := range links {
				got = append(got, link.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func testFetcher() *Fetcher {
	f := NewFetcher(4)
	f.backoff = time.Millisecond
	return f
}

func serve(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return server
}

func TestFetchRetries(t *testing.T) {
	dropConnection := func(w http.ResponseWriter) { panic(http.ErrAbortHandler) }
	status := func(code int) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) { w.WriteHeader(code) }
	}
	tests := []struct {
		name      string
		fail      func(http.ResponseWriter)
		failures  int64
		wantCalls int64
		wantOK    bool
	}{
		{"connection error", dropConnection, 2, 3, true},
		{"429", status(429), 2, 3, true},
		{"503", status(503), 5, 6, true},
		{"gives up", status(503), 100, 6, false},
		{"404 is final", status(404), 1, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int64
			server := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) <= tt.failures {
					// net/http itself may retry a dropped keep-alive connection
					w.Header().Set("Connection", "close")
					tt.fail(w)
					return
				}
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, "ok")
			})
			page, err := testFetcher().Fetch(t.Context(), server.URL)
			if (err == nil) != tt.wantOK {
				t.Errorf("err = %v, want success: %v", err, tt.wantOK)
			}
			if err == nil && string(page.Body) != "ok" {
				t.Errorf("body = %q", page.Body)
			}
			if calls.Load() != tt.wantCalls {
				t.Errorf("made %d requests, want %d", calls.Load(), tt.wantCalls)
			}
		})
	}
}

func TestFetchRejectsUnsuitableBodies(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pdf" {
			w.Header().Set("Content-Type", "application/pdf")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write(make([]byte, maxBodySize+1))
	})
	for _, path := range []string{"/pdf", "/huge"} {
		if _, err := testFetcher().Fetch(t.Context(), server.URL+path); err == nil {
			t.Errorf("fetching %s succeeded, want an error", path)
		}
	}
}

func TestFetchStopsWaitingWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
		time.AfterFunc(50*time.Millisecond, cancel)
	})
	start := time.Now()
	if _, err := testFetcher().Fetch(ctx, server.URL); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %v to stop", elapsed)
	}
}

func TestRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{
		"": 0, "junk": 0, "-5": 0, "7": 7 * time.Second, "99999999999": maxRetryAfter,
		"Mon, 02 Jan 2006 15:04:05 GMT": 0, "Fri, 01 Jan 2100 00:00:00 GMT": maxRetryAfter,
	} {
		if got := retryAfter(header); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", header, got, want)
		}
	}
}

// site serves pages by path and records how often each was requested.
type site struct {
	*httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newSite(t *testing.T, pages map[string]string) *site {
	s := &site{hits: map[string]int{}}
	s.Server = serve(t, func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[r.URL.Path]++
		s.mu.Unlock()
		body, ok := pages[r.URL.Path]
		if target, redirect := strings.CutPrefix(body, "redirect:"); redirect {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, body)
	})
	return s
}

// crawl returns the sorted paths of the pages crawled and of those that failed.
func crawl(t *testing.T, seed string) (pages, failed []string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	path := func(raw string) string { return mustParse(t, raw).Path }
	spider := &Spider{
		Crawlers: 4, Parsers: 2, Fetcher: testFetcher(),
		OnPage:  func(u string) { pages = append(pages, path(u)) },
		OnError: func(u string, err error) { failed = append(failed, path(u)) },
	}
	err = spider.Crawl(ctx, mustParse(t, seed))
	slices.Sort(pages)
	slices.Sort(failed)
	return pages, failed, err
}

func TestCrawlWholeSite(t *testing.T) {
	other := newSite(t, map[string]string{"/": "external"})
	s := newSite(t, map[string]string{
		"/":     `<a href="/a">a</a><a href="` + other.URL + `/">x</a><a href="/missing">m</a><a href="/away">w</a>`,
		"/a":    `<a href="/b">b</a><a href="../c">c</a><a href="/a#self">a</a>`,
		"/b":    `<a href="/">home</a><a href="/a">a</a>`,
		"/c":    `<p>dead end</p>`,
		"/away": "redirect:" + other.URL + "/",
	})
	pages, failed, err := crawl(t, s.URL)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/", "/a", "/b", "/c"}; !slices.Equal(pages, want) {
		t.Errorf("crawled %q, want %q", pages, want)
	}
	if want := []string{"/away", "/missing"}; !slices.Equal(failed, want) {
		t.Errorf("failed %q, want %q", failed, want)
	}
	for path, n := range s.hits {
		if n != 1 {
			t.Errorf("%s requested %d times, want once", path, n)
		}
	}
}

// The backlog outgrows every worker and channel; nothing may be lost or stuck.
func TestCrawlManyPages(t *testing.T) {
	const n = 2000
	pages := map[string]string{}
	var index strings.Builder
	for i := range n {
		fmt.Fprintf(&index, `<a href="/p%d">x</a>`, i)
		pages[fmt.Sprintf("/p%d", i)] = fmt.Sprintf(`<a href="/">x</a><a href="/p%d">x</a><a href="/q%d">x</a>`, (i+1)%n, i)
		pages[fmt.Sprintf("/q%d", i)] = "leaf"
	}
	pages["/"] = index.String()
	got, failed, err := crawl(t, newSite(t, pages).URL)
	if err != nil || len(failed) != 0 {
		t.Fatalf("err = %v, failed = %q", err, failed)
	}
	if len(got) != 2*n+1 {
		t.Errorf("crawled %d pages, want %d", len(got), 2*n+1)
	}
}

func TestCrawlFollowsSeedToNewHost(t *testing.T) {
	target := newSite(t, map[string]string{"/": `<a href="/a">a</a>`, "/a": "leaf"})
	s := newSite(t, map[string]string{"/": "redirect:" + target.URL + "/"})
	pages, _, err := crawl(t, s.URL)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/", "/a"}; !slices.Equal(pages, want) {
		t.Errorf("crawled %q, want %q", pages, want)
	}
}

func TestCrawlFailsIfSeedFails(t *testing.T) {
	if _, _, err := crawl(t, newSite(t, nil).URL); err == nil {
		t.Error("want an error")
	}
}

func TestCrawlStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var n atomic.Int64
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		// an endless site
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<a href="/%d">x</a><a href="/%d">x</a>`, n.Add(1), n.Add(1))
	})
	seen := 0
	spider := &Spider{
		Crawlers: 4, Parsers: 2, Fetcher: testFetcher(),
		OnPage: func(string) {
			if seen++; seen == 20 {
				cancel()
			}
		},
		OnError: func(string, error) {},
	}
	if err := spider.Crawl(ctx, mustParse(t, server.URL)); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestRun(t *testing.T) {
	s := newSite(t, map[string]string{"/": `<a href="/a">a</a><a href="/missing">m</a>`, "/a": "leaf"})
	tests := []struct {
		args []string
		code int
	}{
		{[]string{s.URL}, 0},
		{[]string{"-h"}, 0},
		{[]string{s.URL + "/missing"}, 1},
		{[]string{"not-a-url"}, 2},
		{[]string{"-crawlers", "0", s.URL}, 2},
		{[]string{s.URL, "extra"}, 2},
	}
	for i, tt := range tests {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), tt.args, &stdout, &stderr); code != tt.code {
			t.Errorf("run(%q) = %d, want %d; stderr: %s", tt.args, code, tt.code, &stderr)
		}
		if i == 0 {
			if want := s.URL + "/\n" + s.URL + "/a\n"; stdout.String() != want {
				t.Errorf("stdout = %q, want %q", &stdout, want)
			}
			if !strings.Contains(stderr.String(), "/missing: unexpected status 404") {
				t.Errorf("stderr = %q", &stderr)
			}
		}
	}
}
