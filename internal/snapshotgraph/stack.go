package snapshotgraph

import (
	"math"
	"sort"

	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

// StackObjectCoverageWarning describes a stack reference with unknown pointer fields.
const StackObjectCoverageWarning = "heap dump contains pointers into captured stack frames. Reachability may omit heap objects referenced through stack objects."

type stackFrameRange struct {
	start    uint64
	lastByte uint64
}

func stackFrameRanges(frames []heapsnapshot.StackFrame) []stackFrameRange {
	ranges := make([]stackFrameRange, 0, len(frames))
	for _, frame := range frames {
		if frame.Size == 0 {
			continue
		}
		lastByte := frame.SP + (frame.Size - 1)
		if lastByte < frame.SP {
			lastByte = math.MaxUint64
		}
		ranges = append(ranges, stackFrameRange{start: frame.SP, lastByte: lastByte})
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].start < ranges[j].start })
	// Track the highest end across earlier starts so the search also handles
	// overlapping frame ranges.
	for i := 1; i < len(ranges); i++ {
		ranges[i].lastByte = max(ranges[i-1].lastByte, ranges[i].lastByte)
	}
	return ranges
}

func inStackFrame(ranges []stackFrameRange, addr uint64) bool {
	i := sort.Search(len(ranges), func(i int) bool { return ranges[i].start > addr })
	return i > 0 && addr <= ranges[i-1].lastByte
}
