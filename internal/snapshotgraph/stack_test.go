package snapshotgraph

import (
	"math"
	"slices"
	"testing"

	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

func TestBuildReportsPointersIntoSameGoroutineStack(t *testing.T) {
	snap := &heapsnapshot.HeapSnapshot{
		Objects: []heapsnapshot.Object{{Addr: 0x1000, Size: 16}},
		Goroutines: []heapsnapshot.Goroutine{
			{ID: 1, Frames: []heapsnapshot.StackFrame{
				{SP: 0x2040, Size: 8, PointerAddrs: []uint64{
					0, 0x1008, 0x2020, 0x2047, 0x2048, 0x2080, 0x3000, math.MaxUint64,
				}},
				{SP: 0x2010, Size: 4},
				{SP: math.MaxUint64 - 2, Size: 8},
				{SP: 0x2000, Size: 0x30},
				{SP: 0x2080},
			}},
			{ID: 2, Frames: []heapsnapshot.StackFrame{
				{SP: 0x3000, Size: 8, PointerAddrs: []uint64{0x2020}},
			}},
		},
	}

	a, err := Build(snap, Options{Strict: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Stats.StackFramePointerTargets; got != 3 {
		t.Errorf("stack frame targets = %d, want 3", got)
	}
	if first, second := a.Goroutines[0].StackFramePointerTargets, a.Goroutines[1].StackFramePointerTargets; first != 3 || second != 0 {
		t.Errorf("per-goroutine stack frame targets = %d and %d, want 3 and 0", first, second)
	}
	if roots := a.Goroutines[0].Roots; len(roots) != 1 || roots[0].Ptr != 0x1008 || len(a.Goroutines[1].Roots) != 0 {
		t.Errorf("expected only the heap root, got %+v and %+v", roots, a.Goroutines[1].Roots)
	}
	if !slices.Contains(a.Warnings, StackObjectCoverageWarning) {
		t.Errorf("expected stack object coverage warning, got %v", a.Warnings)
	}
}
