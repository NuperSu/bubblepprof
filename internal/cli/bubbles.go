package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/NuperSu/bubblepprof/internal/addrspace"
	"github.com/NuperSu/bubblepprof/internal/bundle"
	"github.com/NuperSu/bubblepprof/internal/memusage"
)

func runBubbles(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bubbles", flag.ContinueOnError)
	fs.SetOutput(stderr)
	format := fs.String("format", "json", "json or text")
	maxMemRange := fs.Uint64("max-mem-range-bytes", 0, "maximum bytes per heap memory record (0 uses 1 GiB)")
	maxRodata := fs.Int64("max-rodata-bytes", 0, "maximum aggregate read-only segment bytes (0 uses 256 MiB)")
	includeSystem := fs.Bool("include-system", false, "include system/background goroutines")
	gc := fs.Bool("gc", true, "when fetching from a URL, run a garbage collection in the target before the heap dump")
	timeout := fs.Duration("timeout", 5*time.Minute, "total fetch timeout when the argument is a URL")
	target, err := parseWithOneArg(fs, args)
	if err == flag.ErrHelp {
		return exitOK
	}
	if err != nil || (*format != "text" && *format != "json") {
		fmt.Fprintln(stderr, "bubblepprof bubbles: exactly one bundle file or target URL is required")
		fs.Usage()
		return exitUsage
	}
	if *maxRodata < 0 {
		fmt.Fprintln(stderr, "max-rodata-bytes must be non-negative")
		return exitUsage
	}

	b, err := loadBundle(context.Background(), target, *gc, *timeout, *maxRodata)
	if err != nil {
		fmt.Fprintf(stderr, "bubblepprof bubbles: %v\n", err)
		return exitFailure
	}
	defer b.Close()

	resp, err := listBundleBubbles(context.Background(), b, memusage.Options{
		MaxMemRangeBytes:        *maxMemRange,
		IncludeSystemGoroutines: *includeSystem,
	})
	if err != nil {
		_, body := memusage.ErrorResponseFor(err)
		if err := writeIndentedJSON(stdout, body); err != nil {
			fmt.Fprintf(stderr, "bubblepprof: write output: %v\n", err)
			return exitFailure
		}
		return exitFailure
	}
	if *format == "json" {
		if err := writeIndentedJSON(stdout, resp); err != nil {
			fmt.Fprintf(stderr, "bubblepprof: write output: %v\n", err)
			return exitFailure
		}
	} else {
		for _, group := range resp.Bubbles {
			fmt.Fprintf(stdout, "%s: %d goroutines\n", selectorText(group.Labels), group.GoroutineCount)
		}
	}
	return exitOK
}

func listBundleBubbles(ctx context.Context, b *bundle.Bundle, opts memusage.Options) (*memusage.BubblesResponse, error) {
	f, err := os.Open(b.HeapDumpPath)
	if err != nil {
		return nil, fmt.Errorf("open heap dump: %w", err)
	}
	defer f.Close()

	var extra addrspace.Reader
	if b.Segments != nil {
		extra = b.Segments
	}
	return memusage.ListBubbles(ctx, f, f, extra, b.Warnings, opts)
}
