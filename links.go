package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// parseSeed parses the URL to start crawling from.
func parseSeed(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	if !isHTTP(u) || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid url %q: expected something like %s", raw, defaultURL)
	}
	return u, nil
}

func isHTTP(u *url.URL) bool { return u.Scheme == "http" || u.Scheme == "https" }

// normalise returns u in the form used to recognise URLs already visited:
// without a fragment, with a lower-case host and with at least "/" as its path.
func normalise(u *url.URL) *url.URL {
	n := *u
	n.Fragment, n.RawFragment = "", ""
	n.Host = strings.ToLower(n.Host)
	if n.Path == "" {
		n.Path = "/"
	}
	return &n
}

// scope decides which URLs belong to the site being crawled: http or https, on
// the seed's host with or without "www.", at or below the seed's path.
type scope struct {
	hosts map[string]bool
	path  string
}

func newScope(seed *url.URL) *scope {
	s := &scope{hosts: map[string]bool{}, path: strings.TrimRight(seed.Path, "/")}
	s.addHost(seed.Host)
	return s
}

func (s *scope) addHost(host string) { s.hosts[bareHost(host)] = true }

func (s *scope) contains(u *url.URL) bool {
	return isHTTP(u) && s.hosts[bareHost(u.Host)] &&
		(u.Path == s.path || strings.HasPrefix(u.Path, s.path+"/"))
}

func bareHost(host string) string {
	return strings.TrimPrefix(strings.ToLower(host), "www.")
}

// extractLinks returns the normalised http(s) targets of the <a href> tags in
// page, resolved against its URL.
func extractLinks(page *Page) ([]*url.URL, error) {
	body, err := charset.NewReader(bytes.NewReader(page.Body), page.ContentType)
	if errors.Is(err, io.EOF) {
		return nil, nil // empty page
	}
	if err != nil {
		return nil, fmt.Errorf("decoding page: %w", err)
	}
	var links []*url.URL
	tokens := html.NewTokenizer(body)
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			if err := tokens.Err(); !errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("parsing page: %w", err)
			}
			return links, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokens.Token()
			if token.DataAtom != atom.A {
				continue
			}
			for _, attr := range token.Attr {
				if attr.Key != "href" {
					continue
				}
				// A malformed link is the page's problem: skip it, keep the rest
				if link, err := page.URL.Parse(strings.TrimSpace(attr.Val)); err == nil && isHTTP(link) {
					links = append(links, normalise(link))
				}
				break
			}
		}
	}
}
