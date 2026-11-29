package heapdump

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"runtime"
	"testing"

	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

type boundedDump struct {
	*bytes.Reader
	maxRead, maxReadAt, calls int
	cancel                    context.CancelFunc
}

func (r *boundedDump) Read(p []byte) (int, error) {
	r.maxRead = max(r.maxRead, len(p))
	n, err := r.Reader.Read(p)
	if r.cancel != nil && len(p) > 4096 {
		r.cancel()
	}
	return n, err
}
func (r *boundedDump) ReadAt(p []byte, off int64) (int, error) {
	r.maxReadAt = max(r.maxReadAt, len(p))
	r.calls++
	return r.Reader.ReadAt(p, off)
}

func largeLazyFixture(width int, order binary.ByteOrder, fields []heapsnapshot.Field) []byte {
	var buf bytes.Buffer
	writeHeader(&buf)
	writeParams(&buf, heapsnapshot.DumpParams{PtrSize: width, BigEndian: order == binary.BigEndian})
	content := make([]byte, 3<<20)
	for _, off := range []int{0, 8, (1 << 20) + 8, (3 << 20) - 8} {
		copy(content[off:], encodePointer(uint64(0x123400+off), width, order))
	}
	writeUvarint(&buf, tagObject)
	writeUvarint(&buf, 0x1000)
	writeBytes(&buf, content)
	writeFieldList(&buf, fields)
	writeUvarint(&buf, tagEOF)
	return buf.Bytes()
}

func TestLazyBoundedPayloadAndPointerReads(t *testing.T) {
	for _, width := range []int{4, 8} {
		for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
			for _, fields := range [][]heapsnapshot.Field{nil, {
				{Kind: heapsnapshot.FieldKindPtr, Offset: 0},
				{Kind: heapsnapshot.FieldKindPtr, Offset: 8},
				{Kind: heapsnapshot.FieldKindIface, Offset: (1 << 20) + 8 - uint64(width)},
				{Kind: heapsnapshot.FieldKindPtr, Offset: (3 << 20) - 8},
				{Kind: heapsnapshot.FieldKindEface, Offset: 8 - uint64(width)},
				{Kind: heapsnapshot.FieldKindPtr, Offset: 3 << 20},
				{Kind: 99, Offset: 0},
			}} {
				data := largeLazyFixture(width, order, fields)
				for _, strict := range []bool{false, true} {
					opts := Options{KeepPointerOffsets: true, Strict: strict}
					eager, eagerErr := Parse(bytes.NewReader(data), opts)
					r := &boundedDump{Reader: bytes.NewReader(data)}
					lazy, resolver, lazyErr := ParseLazyContents(r, r, opts)
					if (eagerErr == nil) != (lazyErr == nil) {
						t.Fatalf("error parity: %v / %v", eagerErr, lazyErr)
					}
					if eagerErr != nil {
						if eagerErr.Error() != lazyErr.Error() {
							t.Fatalf("error parity: %v / %v", eagerErr, lazyErr)
						}
						continue
					}
					if !reflect.DeepEqual(eager, lazy) {
						t.Fatal("snapshot parity")
					}
					if r.maxRead > 64<<10 || r.maxReadAt > 64<<10 {
						t.Fatalf("unbounded reads: %+v", r)
					}
					if fields == nil && r.calls != 0 {
						t.Fatal("pointer-free object triggered content lookups")
					}
					if fields != nil && r.calls > 4 {
						t.Fatalf("adjacent pointers were not batched: %d", r.calls)
					}
					got, ok := resolver.Read(0x1000+8, uint64(width))
					if !ok || !bytes.Equal(got, encodePointer(0x123408, width, order)) {
						t.Fatal("resolver offset mismatch")
					}
				}
			}
		}
	}
}

func TestLazyBoundedTruncationAndCancellation(t *testing.T) {
	data := largeLazyFixture(8, binary.LittleEndian, nil)
	r := &boundedDump{Reader: bytes.NewReader(data[:len(data)/2])}
	if _, _, err := ParseLazyContents(r, r, Options{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncation: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r = &boundedDump{Reader: bytes.NewReader(data), cancel: cancel}
	if _, _, err := ParseLazyContents(r, r, Options{Context: ctx}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	if r.Len() < len(data)-(128<<10) {
		t.Fatal("continued draining after cancellation")
	}
}

// The fixture is allocated before measurement: parsing a pointer-free object
// must use bounded scratch storage rather than a second copy of its payload.
func TestLazyPointerFreePayloadAllocation(t *testing.T) {
	data := largeLazyFixture(8, binary.LittleEndian, nil)
	r := bytes.NewReader(data)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	snap, _, err := ParseLazyContents(r, r, Options{})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Objects[0].Size != 3<<20 {
		t.Fatal("incorrect object size")
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Fatalf("pointer-free parse allocated %d bytes for a 3 MiB object", allocated)
	}
}

type failingPointerReader struct {
	io.ReaderAt
	calls  int
	err    error
	cancel context.CancelFunc
}

func (r *failingPointerReader) ReadAt(p []byte, off int64) (int, error) {
	r.calls++
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.ReaderAt.ReadAt(p, off)
	if r.cancel != nil {
		r.cancel()
	}
	return n, err
}

func TestLazyPointerReadFailureAndCancellation(t *testing.T) {
	fields := []heapsnapshot.Field{
		{Kind: heapsnapshot.FieldKindPtr, Offset: 0},
		{Kind: heapsnapshot.FieldKindPtr, Offset: 1 << 20},
	}
	data := largeLazyFixture(8, binary.LittleEndian, fields)
	sentinel := errors.New("pointer read failed")
	r := &failingPointerReader{ReaderAt: bytes.NewReader(data), err: sentinel}
	if _, _, err := ParseLazyContents(bytes.NewReader(data), r, Options{}); !errors.Is(err, sentinel) {
		t.Fatalf("pointer read error: %v", err)
	}
	if r.calls != 1 {
		t.Fatalf("retried failed pointer read %d times", r.calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r = &failingPointerReader{ReaderAt: bytes.NewReader(data), cancel: cancel}
	if _, _, err := ParseLazyContents(bytes.NewReader(data), r, Options{Context: ctx}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pointer read cancellation: %v", err)
	}
	if r.calls != 1 {
		t.Fatalf("read after cancellation: %d calls", r.calls)
	}
}

type unusualPointerReader struct {
	io.ReaderAt
	short bool
}

func (r unusualPointerReader) ReadAt(p []byte, off int64) (int, error) {
	if r.short {
		n, _ := r.ReaderAt.ReadAt(p[:len(p)-1], off)
		return n, nil
	}
	n, err := r.ReaderAt.ReadAt(p, off)
	if err == nil {
		err = io.EOF
	}
	return n, err
}

func TestLazyPointerReaderAtContract(t *testing.T) {
	data := largeLazyFixture(8, binary.LittleEndian, []heapsnapshot.Field{{Kind: heapsnapshot.FieldKindPtr, Offset: 0}})
	for _, short := range []bool{false, true} {
		_, _, err := ParseLazyContents(bytes.NewReader(data), unusualPointerReader{bytes.NewReader(data), short}, Options{})
		if short {
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("short nil read: %v", err)
			}
		} else if err != nil {
			t.Fatalf("full EOF read: %v", err)
		}
	}
}

func TestExtractPointersStopsOnReadError(t *testing.T) {
	sentinel := errors.New("read failed")
	for _, kind := range []heapsnapshot.FieldKind{heapsnapshot.FieldKindPtr, heapsnapshot.FieldKindIface} {
		fields := []heapsnapshot.Field{{Kind: kind}, {Kind: 99}}
		reads, warnings := 0, 0
		_, _, err := extractPointersFrom(32, func(uint64) (uint64, bool, error) { reads++; return 0, false, sentinel }, fields, 8, 0, "object", nil, nil, func(string) { warnings++ })
		if !errors.Is(err, sentinel) || reads != 1 || warnings != 0 {
			t.Fatalf("read error did not stop extraction: err=%v reads=%d warnings=%d", err, reads, warnings)
		}
	}
}
