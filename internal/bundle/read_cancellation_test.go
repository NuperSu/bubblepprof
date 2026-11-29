package bundle

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
)

func TestOpenContextStopsExtractionAndRemovesTempFile(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	t.Setenv("TMP", scratch)
	t.Setenv("TEMP", scratch)

	heap := make([]byte, 256<<10)
	copy(heap, "go1.7 heap dump\n")
	var archive bytes.Buffer
	if err := Write(&archive, WriteInput{
		HeapDump:     bytes.NewReader(heap),
		HeapDumpSize: int64(len(heap)),
	}); err != nil {
		t.Fatal(err)
	}
	counted := &countingReader{r: bytes.NewReader(archive.Bytes())}
	tarReader := tar.NewReader(counted)
	for {
		hdr, err := tarReader.Next()
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == HeapDumpMember {
			break
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := &cancelingArchiveReader{
		Reader:    bytes.NewReader(archive.Bytes()),
		remaining: counted.n + (64 << 10),
		cancel:    cancel,
	}
	b, err := OpenContext(ctx, source, ReaderOptions{})
	if b != nil {
		t.Cleanup(func() { _ = b.Close() })
	}
	if b != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("open returned bundle=%v, error=%v", b != nil, err)
	}
	if source.readsAfterCancel != 0 || source.Len() == 0 {
		t.Fatalf("archive continued after cancellation: reads=%d bytes left=%d", source.readsAfterCancel, source.Len())
	}
	entries, err := os.ReadDir(scratch)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("canceled extraction left temporary files: %v", entries)
	}
}

type cancelingArchiveReader struct {
	*bytes.Reader
	remaining        int64
	cancel           context.CancelFunc
	readsAfterCancel int
}

func (r *cancelingArchiveReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		r.readsAfterCancel++
		return r.Reader.Read(p)
	}
	n, err := r.Reader.Read(p[:min(int64(len(p)), r.remaining)])
	r.remaining -= int64(n)
	if r.remaining == 0 {
		r.cancel()
	}
	return n, err
}
