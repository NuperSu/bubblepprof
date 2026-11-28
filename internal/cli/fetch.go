package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const bundlePath = "/debug/memusage/bundle"

// runFetch implements "bubblepprof fetch <url> [-o file] [-gc=true] [-timeout 5m]".
func runFetch(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("o", "", "output file (default bubblepprof-<host>-<unixtime>.tar; \"-\" writes to stdout)")
	gc := fs.Bool("gc", true, "run a garbage collection in the target before the heap dump")
	maxBytes := fs.Int64("max-bytes", 0, "maximum downloaded artifact bytes (0 is unlimited)")
	timeout := fs.Duration("timeout", 5*time.Minute, "total request timeout")
	target, err := parseWithOneArg(fs, args)
	if err == flag.ErrHelp {
		return exitOK
	}
	if err != nil {
		fmt.Fprintln(stderr, "bubblepprof fetch: exactly one target URL is required")
		fs.Usage()
		return exitUsage
	}

	if *maxBytes < 0 || *timeout <= 0 {
		fmt.Fprintln(stderr, "bubblepprof fetch: max-bytes must be non-negative and timeout must be positive")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	body, host, err := fetchBundle(ctx, target, *gc)
	if err != nil {
		fmt.Fprintf(stderr, "bubblepprof fetch: %v\n", err)
		return exitFailure
	}
	defer body.Close()

	name := *out
	automatic := name == ""
	if automatic {
		name = defaultFetchName(host, time.Now().Unix())
	}
	dir := ""
	if name != "-" {
		dir = filepath.Dir(name)
	}
	staged, err := stageDownload(dir, body, *maxBytes)
	if err != nil {
		fmt.Fprintf(stderr, "bubblepprof fetch: download: %v\n", err)
		return exitFailure
	}
	defer os.Remove(staged.Name())
	defer staged.Close()
	if name == "-" {
		if _, err := io.Copy(stdout, staged); err != nil {
			fmt.Fprintln(stderr, err)
			return exitFailure
		}
	} else {
		if err := staged.Close(); err != nil {
			fmt.Fprintln(stderr, err)
			return exitFailure
		}
		if automatic {
			published, err := publishDownload(staged.Name(), name)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return exitFailure
			}
			name = published
		} else if err := os.Rename(staged.Name(), name); err != nil {
			fmt.Fprintln(stderr, err)
			return exitFailure
		}
		fmt.Fprintf(stderr, "wrote %s\n", name)
	}

	return exitOK
}

func defaultFetchName(host string, unixTime int64) string {
	var safe strings.Builder
	for _, r := range host {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			safe.WriteRune(r)
		} else {
			safe.WriteByte('_')
		}
	}
	if safe.Len() == 0 {
		safe.WriteString("host")
	}
	return fmt.Sprintf("bubblepprof-%s-%d.tar", safe.String(), unixTime)
}

// publishDownload publishes a validated spool without replacing an existing
// automatic destination. A hard link is an atomic create-if-absent operation
// on the same filesystem. The exclusive-copy fallback supports filesystems
// that do not provide hard links.
func publishDownload(staged, name string) (string, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 0; ; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d%s", base, i, ext)
		}
		err := os.Link(staged, candidate)
		if err == nil {
			return candidate, nil
		}
		if !errors.Is(err, os.ErrExist) {
			if err := copyExclusive(staged, candidate); err == nil {
				return candidate, nil
			} else if errors.Is(err, os.ErrExist) {
				continue
			} else {
				return "", err
			}
		}
	}
}

func copyExclusive(staged, candidate string) error {
	src, err := os.Open(staged)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		os.Remove(candidate)
		return err
	}
	return nil
}

// saveDownload replaces the destination only after a complete, private download.
func saveDownload(name string, src io.Reader) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".bubblepprof-download-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, copyErr := io.Copy(f, src)
	closeErr := f.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

// fetchBundle issues the GET request and returns the response body and
// the target hostname (for default file naming). The caller must close
// the body.
func fetchBundle(ctx context.Context, target string, gc bool) (io.ReadCloser, string, error) {
	u, err := bundleURL(target, gc)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, "", fmt.Errorf("target returned %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return resp.Body, u.Hostname(), nil
}

// bundleURL normalizes a target URL: a base URL (no /debug/memusage/bundle
// suffix) gets the canonical path appended, and the gc query parameter is
// set explicitly.
func bundleURL(target string, gc bool) (*url.URL, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("invalid target URL %q: %w", target, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("target URL %q must use http or https", target)
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, bundlePath) {
		u.Path = path
	} else {
		u.Path = path + bundlePath
	}
	q := u.Query()
	if gc {
		q.Set("gc", "1")
	} else {
		q.Set("gc", "0")
	}
	u.RawQuery = q.Encode()
	return u, nil
}
