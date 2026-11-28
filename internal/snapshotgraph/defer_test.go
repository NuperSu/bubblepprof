package snapshotgraph

import (
	"testing"

	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

func TestMixedStackHeapDefers(t *testing.T) {
	snap := &heapsnapshot.HeapSnapshot{
		Objects: []heapsnapshot.Object{
			{Addr: 0x1000, Size: 32},
			{Addr: 0x2000, Size: 16, PointerAddrs: []uint64{0x3000}},
			{Addr: 0x3000, Size: 64},
			{Addr: 0x4000, Size: 16},
		},
		Goroutines: []heapsnapshot.Goroutine{{ID: 9, Defer: 0x9000, Defers: []heapsnapshot.Defer{
			{Addr: 0x9000, Func: 0, Link: 0x1000},
			{Addr: 0x1000, Func: 0x2000, Link: 0x9100},
			{Addr: 0x9100, Func: 0x4000},
		}}},
	}
	a := mustBuild(t, snap)
	gr := a.Goroutines[0]
	if len(gr.Roots) != 3 {
		t.Fatalf("roots = %+v", gr.Roots)
	}
	for _, root := range gr.Roots {
		if root.Kind != "defer" || root.Detail == "" {
			t.Fatalf("missing defer provenance: %+v", root)
		}
	}
	for _, addr := range []uint64{0x1000, 0x2000, 0x3000, 0x4000} {
		if _, ok := gr.Reachable[idFor(t, a.Graph, addr)]; !ok {
			t.Fatalf("missing reachable object 0x%x", addr)
		}
	}
	if len(gr.Reachable) != 4 {
		t.Fatalf("reachable = %v", gr.Reachable)
	}
	if a.Stats.UnresolvedGoroutineRoots != 0 {
		t.Fatalf("unresolved roots = %d", a.Stats.UnresolvedGoroutineRoots)
	}
}

func TestDeferHeadFallback(t *testing.T) {
	for _, recordAddr := range []uint64{0x1000, 0x9000} {
		snap := &heapsnapshot.HeapSnapshot{
			Objects:    []heapsnapshot.Object{{Addr: 0x1000, Size: 32}},
			Goroutines: []heapsnapshot.Goroutine{{ID: 9, Defer: 0x1000, Defers: []heapsnapshot.Defer{{Addr: recordAddr}}}},
		}
		a := mustBuild(t, snap)
		if roots := a.Goroutines[0].Roots; len(roots) != 1 || roots[0].Ptr != 0x1000 {
			t.Fatalf("record 0x%x: roots = %+v", recordAddr, roots)
		}
	}
}
