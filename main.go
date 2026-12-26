// Command go-spidey crawls a website and prints the URL of every page it finds.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const defaultURL = "https://bbc.co.uk/"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal, restore the default handling so that a second one kills us.
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run is main without the process globals. It returns the exit code.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("go-spidey", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintf(stderr, "Usage: go-spidey [flags] [url]\n\nCrawls url (default %s) and prints each page found.\n\n", defaultURL)
		flags.PrintDefaults()
	}
	crawlers := flags.Int("crawlers", defaultCrawlers, "number of concurrent requests")
	parsers := flags.Int("parsers", defaultParsers, "number of pages parsed in parallel")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() > 1 || *crawlers < 1 || *parsers < 1 {
		flags.Usage()
		return 2
	}
	target := defaultURL
	if flags.NArg() == 1 {
		target = flags.Arg(0)
	}
	seed, err := parseSeed(target)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	spider := &Spider{
		Crawlers: *crawlers,
		Parsers:  *parsers,
		Fetcher:  NewFetcher(*crawlers),
		OnPage:   func(url string) { fmt.Fprintln(stdout, url) },
		OnError:  func(url string, err error) { fmt.Fprintf(stderr, "%s: %v\n", url, err) },
	}
	if err := spider.Crawl(ctx, seed); err != nil {
		fmt.Fprintf(stderr, "crawl failed: %v\n", err)
		return 1
	}
	return 0
}
