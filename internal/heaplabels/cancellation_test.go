package heaplabels

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

type trackedHeapReader struct {
	ctx         context.Context
	memory      *Memory
	afterCancel int
}

func (r *trackedHeapReader) ReadAtAddr(addr, size uint64) ([]byte, bool) {
	if r.ctx.Err() != nil {
		r.afterCancel++
	}
	return r.memory.ReadAtAddr(addr, size)
}

type cancelStringReader struct {
	cancel context.CancelFunc
	reads  int
}

func (r *cancelStringReader) ReadAtAddr(addr, size uint64) ([]byte, bool) {
	r.reads++
	r.cancel()
	return []byte("x"), true
}

func TestDecodeAllContextStopsAfterFirstStringRead(t *testing.T) {
	layout := mustManualLayout(t, 0x10)
	g := make([]byte, 0x20)
	binary.LittleEndian.PutUint64(g[0x10:], 0x1000)
	header := make([]byte, 24)
	binary.LittleEndian.PutUint64(header, 0x2000)
	binary.LittleEndian.PutUint64(header[8:], 3)
	binary.LittleEndian.PutUint64(header[16:], 3)
	pairs := make([]byte, 3*32)
	for i := 0; i < 6; i++ {
		binary.LittleEndian.PutUint64(pairs[i*16:], uint64(0x3000+i*16))
		binary.LittleEndian.PutUint64(pairs[i*16+8:], 1)
	}
	snap := &heapsnapshot.HeapSnapshot{
		Objects:    []heapsnapshot.Object{{Addr: 0x500, Contents: g}, {Addr: 0x1000, Contents: header}, {Addr: 0x2000, Contents: pairs}},
		Goroutines: []heapsnapshot.Goroutine{{ID: 1, Addr: 0x500}, {ID: 2, Addr: 0x500}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	extra := &cancelStringReader{cancel: cancel}
	heap := &trackedHeapReader{ctx: ctx, memory: NewMemory(snap)}
	_, err := DecodeAllContext(ctx, snap, layout, Options{ExtraStringMemory: extra, HeapMemory: NewMemoryFromReader(heap)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want cancellation", err)
	}
	if heap.afterCancel != 0 {
		t.Fatalf("heap reads after cancellation = %d", heap.afterCancel)
	}
	if extra.reads != 1 {
		t.Fatalf("string reads = %d, want 1", extra.reads)
	}
}

func TestDecodeAllContextAlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := DecodeAllContext(ctx, nil, mustManualLayout(t, 0x10), Options{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}
