package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/NuperSu/bubblepprof/internal/bundle"
)

func TestAnalysisCommandsHonorRodataBudget(t *testing.T) {
	var archive bytes.Buffer
	dump := emptyHeapDumpFixture()
	if err := bundle.Write(&archive, bundle.WriteInput{
		HeapDump: bytes.NewReader(dump), HeapDumpSize: int64(len(dump)),
		Segments: []bundle.Segment{{Addr: 0x1000, Size: 4, Perms: "r--", R: bytes.NewReader([]byte("data"))}},
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "capture.tar")
	if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	queries := filepath.Join(t.TempDir(), "queries.json")
	if err := os.WriteFile(queries, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	commands := map[string][]string{
		"inspect":   {path},
		"labels":    {path},
		"query":     {path, "--labels", "worker=yes"},
		"explore":   {path, "--queries", queries},
		"top":       {path, "--by", "worker"},
		"compare":   {path, "--a", "worker=yes", "--b", "worker=no"},
		"shared":    {path, "--a", "worker=yes", "--b", "worker=no"},
		"exclusive": {path, "--labels", "worker=yes"},
		"objects":   {path, "--labels", "worker=yes"},
		"explain":   {path, "--labels", "worker=yes"},
		"export":    {path, "--labels", "worker=yes", "--format", "json"},
		"diff":      {path, path, "--labels", "worker=yes"},
	}
	for command, args := range commands {
		t.Run(command, func(t *testing.T) {
			limitedArgs := append([]string{command}, args...)
			limitedArgs = append(limitedArgs, "--max-rodata-bytes=3")
			var out, stderr bytes.Buffer
			if code := Main(limitedArgs, &out, &stderr); code != exitFailure {
				t.Fatalf("limited code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
			}
			if !bytes.Contains(stderr.Bytes(), []byte("max-rodata-bytes")) {
				t.Fatalf("limit error does not identify override flag: %s", stderr.String())
			}

			overrideArgs := append([]string{command}, args...)
			overrideArgs = append(overrideArgs, "--max-rodata-bytes=4")
			out.Reset()
			stderr.Reset()
			if code := Main(overrideArgs, &out, &stderr); code != exitOK {
				t.Fatalf("override code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
			}
		})
	}
}

func TestNegativeRodataBudgetRejectedBeforeOpeningBundle(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.tar")
	for _, args := range [][]string{{"inspect", missing}, {"query", missing, "--labels", "worker=yes"}} {
		var out, stderr bytes.Buffer
		code := Main(append(args, "--max-rodata-bytes=-1"), &out, &stderr)
		if code != exitUsage || !bytes.Contains(stderr.Bytes(), []byte("max-rodata-bytes must be non-negative")) {
			t.Fatalf("code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}
	}
}

func TestRodataBudgetFlagAppearsInAnalysisHelp(t *testing.T) {
	for _, command := range []string{"inspect", "labels", "query", "explore", "top", "compare", "shared", "exclusive", "objects", "explain", "export", "diff"} {
		t.Run(command, func(t *testing.T) {
			var out, stderr bytes.Buffer
			if code := Main([]string{command, "-h"}, &out, &stderr); code != exitOK {
				t.Fatalf("code=%d stderr=%s", code, stderr.String())
			}
			if !bytes.Contains(stderr.Bytes(), []byte("-max-rodata-bytes")) {
				t.Fatalf("help lacks rodata limit: %s", stderr.String())
			}
		})
	}
}
