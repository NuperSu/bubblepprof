// Package snapshotgraph turns a parsed heapsnapshot.HeapSnapshot into a
// compact process-wide object graph with per-goroutine and process-global
// reachability sets.
//
// The package does not depend on Delve and does not parse heap dumps itself.
// It only resolves raw pointer addresses produced by the heap dump parser
// into object IDs, builds graph edges, and walks the graph.
package snapshotgraph

import "sort"

// ObjectID identifies one object in a Graph. It is also the object's index
// in Graph.Objects.
type ObjectID uint32

// Object is one heap object in the resolved graph.
type Object struct {
	ID       ObjectID
	Addr     uint64
	Size     uint64
	Children []ObjectID
}

// ObjectRange is one half-open address range [Start, End) covered by a
// single object. Used for interior-pointer resolution. Zero-sized objects
// are intentionally not registered as ranges.
type ObjectRange struct {
	Start uint64
	End   uint64
	ID    ObjectID
}

// Reference preserves one resolved pointer slot. Multiple slots may target the
// same object; Children remains deduplicated. OffsetKnown distinguishes missing
// provenance from the valid offset zero.
type Reference struct {
	Target      ObjectID
	Pointer     uint64
	Offset      uint64
	OffsetKnown bool
}

type FrameInfo struct {
	SP         uint64
	Depth      uint64
	EntryPC    uint64
	CurrentPC  uint64
	ContinuePC uint64
}

// Graph holds the compact process-wide object graph.
type Graph struct {
	Objects []Object
	ByAddr  map[uint64]ObjectID

	// References is optional and indexed by source ObjectID.
	References [][]Reference

	// ranges is sorted by Start. Used by FindObjectContaining for interior
	// pointer lookups. Zero-sized objects are not in ranges.
	ranges []ObjectRange
}

// validID reports whether id is a valid index into g.Objects.
func (g *Graph) validID(id ObjectID) bool {
	return g != nil && uint64(id) < uint64(len(g.Objects))
}

// FindObjectContaining resolves a non-zero pointer value to the object
// that contains it. The lookup supports interior pointers: a pointer
// somewhere inside an object's payload still resolves to that object.
// Address zero is treated as nil and never resolves.
func (g *Graph) FindObjectContaining(ptr uint64) (ObjectID, bool) {
	if g == nil || ptr == 0 {
		return 0, false
	}
	if id, ok := g.ByAddr[ptr]; ok {
		return id, true
	}
	if len(g.ranges) == 0 {
		return 0, false
	}
	idx := sort.Search(len(g.ranges), func(i int) bool {
		return g.ranges[i].Start > ptr
	})
	if idx == 0 {
		return 0, false
	}
	r := g.ranges[idx-1]
	if ptr < r.End {
		return r.ID, true
	}
	return 0, false
}

// RootRef is one resolved pointer from a stack frame, global root, or
// finalizer record into a heap object.
type RootRef struct {
	ObjectID ObjectID
	Ptr      uint64
	SlotAddr uint64
	Kind     string
	Detail   string
	Frame    *FrameInfo
}

// GoroutineReachability is the reachability set rooted at a single
// goroutine's stack roots.
//
// IsSystem and IsBackground are forwarded from the parsed goroutine
// record. Runtime-internal goroutines (g0, GC workers, the finalizer
// goroutine, etc.) hold pointers into runtime metadata that can pollute
// per-goroutine attribution if folded into user-visible bubbles. Phase 4
// keeps them in the analysis but tags them so later phases can filter.
//
// Reachable is populated by ComputeReachability, not Build. Callers that
// only need a label-selected subset (e.g. /debug/memusage) can ignore it
// and walk the graph themselves from Roots.
type GoroutineReachability struct {
	GoroutineID  uint64
	IsSystem     bool
	IsBackground bool
	Roots        []RootRef
	Reachable    map[ObjectID]struct{}

	// StackFramePointerTargets counts unresolved frame slots whose values point
	// into this goroutine's captured stack frames.
	StackFramePointerTargets int
}

// GlobalReachability is the reachability set rooted at process-wide
// roots: data, bss, otherroot, finalizer, queued_finalizer.
//
// Reachable is populated by ComputeReachability, not Build.
type GlobalReachability struct {
	Roots     []RootRef
	Reachable map[ObjectID]struct{}
}

// Analysis is the full output of Build: a resolved object graph plus
// reachability sets and summary stats.
type Analysis struct {
	Graph      *Graph
	Goroutines []GoroutineReachability
	Globals    GlobalReachability

	Warnings []string
	Stats    Stats
}

// StructuralStats contains the counters available after graph construction.
//
// Pointer accounting (object pointer slots):
//
//	RawObjectPointers       = total pointer values seen in object slots,
//	                          including zero pointers
//	ZeroObjectPointers      = how many of those were zero (nil)
//	ResolvedObjectPointers  = non-zero pointers that resolved to a heap
//	                          object (pre-dedup)
//	UnresolvedObjectPointers = non-zero pointers that did not resolve
//	Edges                   = deduplicated child edges in the graph
//
// Invariant:
//
//	RawObjectPointers = ZeroObjectPointers + ResolvedObjectPointers + UnresolvedObjectPointers
//
// (Iface/eface data-word edges are decoded at the parser level — see
// ParseStats.InterfaceFieldsDecoded / EfaceFieldsDecoded — and included in
// PointerAddrs before the graph builder runs, so they contribute to
// RawObjectPointers. For current Go runtime versions these counts are always
// zero because the dump writer only emits fieldKindPtr from GC bitmaps.)
//
// Root accounting tracks unresolved root pointers separately by source
// category so it is clear whether missing reachability is due to objects,
// goroutine stacks, globals, or finalizers.
type StructuralStats struct {
	Objects                int
	ObjectBytes            uint64
	Edges                  int
	RawObjectPointers      int
	ZeroObjectPointers     int
	ResolvedObjectPointers int

	UnresolvedPointers       int
	UnresolvedObjectPointers int
	UnresolvedGoroutineRoots int
	UnresolvedGlobalRoots    int
	UnresolvedFinalizerRoots int
	StackFramePointerTargets int

	Goroutines            int
	SystemGoroutines      int
	GoroutineRootPointers int
	GlobalRoots           int
}

// Stats also tracks whole-process counters populated by ComputeReachability.
type Stats struct {
	StructuralStats
	GoroutineReachableObjects int
	GlobalReachableObjects    int
	UnreachableObjects        int

	SharedByGoroutinesObjects int
}

// Options tunes the builder. Strict turns warnings into errors.
type Options struct {
	Strict         bool
	KeepProvenance bool
}
