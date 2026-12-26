# go-spidey

A simple web crawler written in Go: a rewrite of [spidey](https://github.com/maabdelatif/spidey).

It starts at a URL, follows the links that stay on the same site, and prints each page it finds.

## Usage

Requires the Go version in [`go.mod`](go.mod) or newer.

```shell
go build
./go-spidey                          # crawls https://bbc.co.uk/
./go-spidey https://example.com
./go-spidey https://example.com/docs # only /docs and the pages below it
```

| Flag | Default | Meaning |
|---|---|---|
| `-crawlers` | 10 | number of concurrent requests |
| `-parsers` | number of CPUs | number of pages parsed in parallel |

Pages go to stdout, and URLs that could not be crawled go to stderr with the reason. The exit code is `0` when the
crawl finishes, `1` if the first page fails or the crawl is interrupted, and `2` for a usage error.

```shell
go test -race ./...
```

## Design

```
                 ┌─────────────┐
     ┌───────────┤ coordinator │◄──────────┐
     │ urls      └──────▲──────┘           │ results
     │                  │ failures         │ (links)
┌────▼─────┐            │            ┌─────┴────┐
│ crawlers ├────────────┘            │ parsers  │
│          ├────────────────────────►│          │
└──────────┘          pages          └──────────┘
```

- Crawlers (I/O bound) and parsers (CPU bound) are separate goroutine pools that scale separately.
- The coordinator alone holds the visited set, the backlog and the number of unfinished URLs. The crawl is done when
  that number reaches zero.
- The channels are unbuffered, so page bodies cannot pile up in memory. The coordinator is always ready to receive
  results, so the cycle cannot deadlock.
- Network errors, HTTP 429 and 5xx are tried up to 6 times, with exponential backoff and jitter, honouring
  `Retry-After` up to a minute.
- Only HTML responses of up to 10 MiB are read.
- A site is the first URL's host, with or without `www.`, over http or https. If the first URL redirects to another
  host, that host is included too.

## TODO

- Respect `robots.txt`
- Allow for the use of proxies or multiple IP bindings to work around IP blocking
- The visited set and backlog live in memory, so they grow with the size of the site
- Crawl clickable links, which requires running JavaScript
