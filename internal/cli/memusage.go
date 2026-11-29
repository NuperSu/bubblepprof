package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/NuperSu/bubblepprof/internal/bundle"
	"github.com/NuperSu/bubblepprof/internal/memusage"
	"github.com/NuperSu/bubblepprof/internal/offline"
)

// labelsFlag accumulates -labels k=v[,k=v...] values.
type labelsFlag map[string]string

func (f labelsFlag) String() string {
	parts := make([]string, 0, len(f))
	for k, v := range f {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, ",")
}

func (f labelsFlag) Set(value string) error {
	for _, item := range strings.Split(value, ",") {
		if err := f.setOne(item); err != nil {
			return err
		}
	}
	return nil
}

func (f labelsFlag) setOne(value string) error {
	k, v, ok := strings.Cut(value, "=")
	if !ok || k == "" {
		return fmt.Errorf("label %q is not of the form key=value", value)
	}
	f[k] = v
	return nil
}

// exactLabelFlag accumulates one exact -label k=v value. It exists for
// label values containing commas, which cannot be represented
// unambiguously in the comma-separated -labels form.
type exactLabelFlag struct {
	labels labelsFlag
}

func (f exactLabelFlag) String() string { return f.labels.String() }

func (f exactLabelFlag) Set(value string) error {
	return f.labels.setOne(value)
}

// runMemUsage implements
// "bubblepprof memusage <bundle-or-url> -labels k=v[,k=v...]".
func runMemUsage(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("memusage", flag.ContinueOnError)
	fs.SetOutput(stderr)
	labels := labelsFlag{}
	fs.Var(labels, "labels", "comma-separated label selector key=value[,key=value...] (repeatable)")
	fs.Var(exactLabelFlag{labels: labels}, "label", "single label selector key=value (repeat for values containing commas)")
	maxMemRange := fs.Uint64("max-mem-range-bytes", 0, "maximum bytes per heap memory record (0 uses 1 GiB)")
	maxRodata := fs.Int64("max-rodata-bytes", 0, "maximum aggregate read-only segment bytes (0 uses 256 MiB)")
	includeSystem := fs.Bool("include-system", false, "let system/background goroutines participate in label matching")
	gc := fs.Bool("gc", true, "when fetching from a URL, run a garbage collection in the target before the heap dump")
	timeout := fs.Duration("timeout", 5*time.Minute, "total fetch timeout when the argument is a URL")
	format := fs.String("format", "json", "output format: json or text")
	target, err := parseWithOneArg(fs, args)
	if err == flag.ErrHelp {
		return exitOK
	}
	if err != nil {
		fmt.Fprintln(stderr, "bubblepprof memusage: exactly one bundle file or target URL is required")
		fs.Usage()
		return exitUsage
	}
	if *maxRodata < 0 {
		fmt.Fprintln(stderr, "max-rodata-bytes must be non-negative")
		return exitUsage
	}
	if len(labels) == 0 {
		fmt.Fprintln(stderr, "bubblepprof memusage: -labels or -label is required")
		fs.Usage()
		return exitUsage
	}
	if *format != "json" && *format != "text" {
		fmt.Fprintf(stderr, "bubblepprof memusage: invalid -format %q; use json or text\n", *format)
		return exitUsage
	}

	b, err := loadBundle(context.Background(), target, *gc, *timeout, *maxRodata)
	if err != nil {
		fmt.Fprintf(stderr, "bubblepprof memusage: %v\n", err)
		return exitFailure
	}
	defer b.Close()

	resp, err := analyzeBundle(context.Background(), b, memusage.Request{Labels: labels}, memusage.Options{
		MaxMemRangeBytes:        *maxMemRange,
		IncludeSystemGoroutines: *includeSystem,
	})
	if err != nil {
		_, body := memusage.ErrorResponseFor(err)
		if err := writeMemUsageOutput(stdout, *format, body); err != nil {
			fmt.Fprintf(stderr, "bubblepprof: write output: %v\n", err)
			return exitFailure
		}
		return exitFailure
	}
	if err := writeMemUsageOutput(stdout, *format, resp); err != nil {
		fmt.Fprintf(stderr, "bubblepprof: write output: %v\n", err)
		return exitFailure
	}
	return exitOK
}

func loadBundle(ctx context.Context, target string, gc bool, timeout time.Duration, maxRodata int64) (*bundle.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxRodata < 0 {
		return nil, fmt.Errorf("max-rodata-bytes must be non-negative")
	}
	src, err := openBundleSource(ctx, target, gc, timeout)
	if err != nil {
		return nil, err
	}
	b, openErr := bundle.OpenContext(ctx, src, bundle.ReaderOptions{MaxRodataBytes: maxRodata})
	closeErr := src.Close()
	if openErr != nil {
		return nil, openErr
	}
	if closeErr != nil {
		_ = b.Close()
		return nil, fmt.Errorf("close bundle source: %w", closeErr)
	}
	return b, nil
}

// analyzeBundle feeds an opened bundle into the shared analysis
// pipeline.
func analyzeBundle(ctx context.Context, b *bundle.Bundle, req memusage.Request, opts memusage.Options) (*memusage.Response, error) {
	s, err := offline.LoadBundle(ctx, b, opts)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return s.Query(ctx, req)
}

// openBundleSource returns a reader over the bundle bytes: the file
// itself for a path argument, or the HTTP response body for a URL
// argument. bundle.Open consumes the source completely before analysis
// starts, so the target connection is not held during the slow analysis
// phase and there is no need to write an intermediate copy of the tar.
func openBundleSource(parent context.Context, arg string, gc bool, timeout time.Duration) (io.ReadCloser, error) {
	// URL schemes are case-insensitive (RFC 3986).
	lower := strings.ToLower(arg)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return os.Open(arg)
	}

	ctx, cancel := context.WithTimeout(parent, timeout)
	body, _, err := fetchBundle(ctx, arg, gc)
	if err != nil {
		cancel()
		return nil, err
	}
	return &cancelOnClose{ReadCloser: body, cancel: cancel}, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (r *cancelOnClose) Close() error {
	err := r.ReadCloser.Close()
	r.cancel()
	return err
}

func writeIndentedJSON(w io.Writer, v any) error {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(&outputWriter{Writer: w}, "%s\n", out)
	return err
}

func writeMemUsageOutput(w io.Writer, format string, v any) error {
	if format == "json" {
		return writeIndentedJSON(w, v)
	}
	output := &outputWriter{Writer: w}
	w = output
	switch value := v.(type) {
	case *memusage.Response:
		writeMemUsageText(w, value)
	case *memusage.ErrorResponse:
		writeErrorText(w, value)
	default:
		fmt.Fprintf(w, "error: unsupported text output type %T\n", v)
	}
	return output.err
}

func writeMemUsageText(w io.Writer, resp *memusage.Response) {
	keys := make([]string, 0, len(resp.Labels))
	for key := range resp.Labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	fmt.Fprintln(w, "labels:")
	for _, key := range keys {
		fmt.Fprintf(w, "  %s=%s\n", strconv.Quote(key), strconv.Quote(resp.Labels[key]))
	}
	fmt.Fprintf(w, "matched_goroutines: %d\n", resp.MatchedGoroutines)
	fmt.Fprintf(w, "reachable_objects: %d\n", resp.ReachableObjects)
	fmt.Fprintf(w, "reachable_bytes: %d\n", resp.ReachableBytes)
	fmt.Fprintf(w, "global_overlap_objects: %d\n", resp.GlobalOverlapObjects)
	fmt.Fprintf(w, "global_overlap_bytes: %d\n", resp.GlobalOverlapBytes)
	fmt.Fprintf(w, "system_overlap_objects: %d\n", resp.SystemOverlapObjects)
	fmt.Fprintf(w, "system_overlap_bytes: %d\n", resp.SystemOverlapBytes)
	for _, warning := range resp.Warnings {
		fmt.Fprintf(w, "warning: %s\n", warning)
	}
}

func writeErrorText(w io.Writer, resp *memusage.ErrorResponse) {
	fmt.Fprintf(w, "error: %s\n", strconv.Quote(resp.Error))
	fmt.Fprintf(w, "code: %s\n", strconv.Quote(resp.Code))
	if resp.GoVersion != "" {
		fmt.Fprintf(w, "go_version: %s\n", strconv.Quote(resp.GoVersion))
	}
	if resp.GOARCH != "" {
		fmt.Fprintf(w, "goarch: %s\n", strconv.Quote(resp.GOARCH))
	}
	for _, warning := range resp.Warnings {
		fmt.Fprintf(w, "warning: %s\n", strconv.Quote(warning))
	}
}
