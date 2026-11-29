package cli

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NuperSu/bubblepprof/internal/bundle"
	"github.com/NuperSu/bubblepprof/internal/memusage"
)

type failedOutput struct {
	err   error
	short bool
}

func (w failedOutput) Write(p []byte) (int, error) {
	if w.short {
		return len(p) / 2, nil
	}
	return 0, w.err
}

type delayedOutputFailure struct {
	remaining int
	err       error
}

func (w *delayedOutputFailure) Write(p []byte) (int, error) {
	if len(p) <= w.remaining {
		w.remaining -= len(p)
		return len(p), nil
	}
	n := w.remaining
	w.remaining = 0
	return n, w.err
}

func emptyHeapDumpFixture() []byte {
	dump := []byte("go1.7 heap dump\n")
	for _, v := range []uint64{6, 0, 8, 0, 0} {
		dump = binary.AppendUvarint(dump, v)
	}
	for _, s := range []string{"amd64", "go1.26.9"} {
		dump = binary.AppendUvarint(dump, uint64(len(s)))
		dump = append(dump, s...)
	}
	return append(dump, 1, 0) // CPU count, EOF record.
}

func TestMainOutputFailures(t *testing.T) {
	dump := emptyHeapDumpFixture()
	var capture bytes.Buffer
	if err := bundle.Write(&capture, bundle.WriteInput{HeapDump: bytes.NewReader(dump), HeapDumpSize: int64(len(dump))}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "capture.tar")
	if err := os.WriteFile(path, capture.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	queries := filepath.Join(t.TempDir(), "queries.json")
	if err := os.WriteFile(queries, []byte(`[{"labels":{"tenant":"a"}}]`), 0600); err != nil {
		t.Fatal(err)
	}
	cases := [][]string{
		{"version"}, {"help"},
		{"query", path, "--labels", "tenant=a"},
		{"query", path, "--labels", "tenant=a", "--format", "text"},
		{"labels", path},
		{"inspect", path}, {"inspect", path, "--format", "json"},
		{"top", path, "--by", "tenant"},
		{"compare", path, "--a", "tenant=a", "--b", "tenant=b"},
		{"objects", path, "--labels", "tenant=a"},
		{"explore", path, "--queries", queries},
		{"diff", path, path, "--labels", "tenant=a"},
		{"diff", path, path, "--labels", "tenant=a", "--format", "json"},
	}
	sentinel := errors.New("output unavailable")
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out, stderr bytes.Buffer
			if code := Main(args, &out, &stderr); code != exitOK {
				t.Fatalf("baseline code=%d: %s", code, &stderr)
			}
			if out.Len() == 0 {
				t.Fatal("baseline wrote no stdout")
			}
			for _, writer := range []io.Writer{failedOutput{err: sentinel}, failedOutput{short: true}, &delayedOutputFailure{remaining: out.Len() / 2, err: sentinel}} {
				stderr.Reset()
				if code := Main(args, writer, &stderr); code != exitFailure {
					t.Fatalf("code=%d: %s", code, &stderr)
				}
				want := sentinel.Error()
				if failed, ok := writer.(failedOutput); ok && failed.short {
					want = io.ErrShortWrite.Error()
				}
				if !strings.Contains(stderr.String(), want) {
					t.Fatalf("missing write failure %q: %s", want, &stderr)
				}
			}
		})
	}
}

func TestOutputHelpersReturnErrors(t *testing.T) {
	sentinel := errors.New("output unavailable")
	for _, format := range []string{"json", "text"} {
		for _, value := range []any{&memusage.Response{}, &memusage.ErrorResponse{Error: "analysis failed"}} {
			if err := writeMemUsageOutput(failedOutput{err: sentinel}, format, value); !errors.Is(err, sentinel) {
				t.Fatalf("%s %T: %v", format, value, err)
			}
		}
	}
	if err := writeIndentedJSON(io.Discard, make(chan int)); err == nil {
		t.Fatal("encoding error discarded")
	}
}
