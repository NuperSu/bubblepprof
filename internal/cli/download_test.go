package cli

import (
	"bytes"
	"github.com/NuperSu/bubblepprof/internal/bundle"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func validDownloadBundle(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	dump := []byte("go1.7 heap dump\n\x00")
	if err := bundle.Write(&out, bundle.WriteInput{HeapDump: bytes.NewReader(dump), HeapDumpSize: int64(len(dump))}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestPublishDownloadCollisionAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	staged := filepath.Join(dir, ".staged")
	if err := os.WriteFile(staged, []byte("validated"), 0600); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, defaultFetchName("127.0.0.1", 123))
	if err := os.WriteFile(name, []byte("prior capture"), 0600); err != nil {
		t.Fatal(err)
	}
	const writers = 8
	var wg sync.WaitGroup
	paths := make(chan string, writers)
	errs := make(chan error, writers)
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path, err := publishDownload(staged, name)
			if err != nil {
				errs <- err
				return
			}
			paths <- path
		}()
	}
	wg.Wait()
	close(paths)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for path := range paths {
		if seen[path] {
			t.Fatalf("duplicate published path %q", path)
		}
		seen[path] = true
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "validated" {
			t.Fatalf("path=%q data=%q err=%v", path, data, err)
		}
	}
	if len(seen) != writers {
		t.Fatalf("published %d paths, want %d", len(seen), writers)
	}
	data, err := os.ReadFile(name)
	if err != nil || string(data) != "prior capture" {
		t.Fatalf("prior destination changed: data=%q err=%v", data, err)
	}
}

func TestDefaultFetchNameSanitizesHost(t *testing.T) {
	if got, want := defaultFetchName("fe80::1%eth0", 123), "bubblepprof-fe80__1_eth0-123.tar"; got != want {
		t.Fatalf("name=%q want %q", got, want)
	}
}

func TestDownloadValidationAndSizeLimit(t *testing.T) {
	valid := validDownloadBundle(t)
	for _, tc := range []struct {
		name  string
		data  []byte
		limit int64
		ok    bool
	}{{"valid", valid, int64(len(valid)), true}, {"html", []byte("<html>error</html>"), 0, false}, {"truncated", valid[:len(valid)-512], 0, false}, {"limit", valid, int64(len(valid) - 1), false}, {"negative", valid, -1, false}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f, err := stageDownload(dir, bytes.NewReader(tc.data), tc.limit)
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				data, e := io.ReadAll(f)
				if e != nil || !bytes.Equal(data, valid) {
					t.Fatal(e)
				}
				f.Close()
				os.Remove(f.Name())
			} else if err == nil {
				f.Close()
				t.Fatal("accepted invalid download")
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Fatal("spool leak", entries)
			}
		})
	}
}
func TestFetchInvalidArchivePreservesDestinationAndStdout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("invalid archive")) }))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "capture.tar")
	os.WriteFile(dest, []byte("old"), 0600)
	for _, output := range []string{dest, "-"} {
		var out, errs bytes.Buffer
		if code := Main([]string{"fetch", srv.URL, "-o", output}, &out, &errs); code != exitFailure {
			t.Fatal(code)
		}
		if out.Len() != 0 {
			t.Fatal("invalid bytes written to stdout")
		}
	}
	data, _ := os.ReadFile(dest)
	if string(data) != "old" {
		t.Fatal("destination replaced")
	}
}
