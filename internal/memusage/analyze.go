package memusage

import (
	"context"
	"fmt"
	"io"
	"runtime/trace"

	"github.com/NuperSu/bubblepprof/internal/addrspace"
	"github.com/NuperSu/bubblepprof/internal/heapdump"
	"github.com/NuperSu/bubblepprof/internal/heaplabels"
	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

// AnalyzeDump runs the analyse side of the /debug/memusage pipeline
// against an already-captured heap dump: parse, heap-native label
// recovery, graph build, and a reusable session query from matched
// roots. It is the shared core behind both the in-process endpoint
// ((*Computer).Compute) and the external analyser (bundle + CLI), so
// error codes and diagnostics are identical in both modes.
//
// r and ra must view the same dump bytes: r is streamed by the parser
// while ra serves lazy object-content reads, and both must remain valid
// until AnalyzeDump returns (an *os.File satisfies both).
//
// extra is the optional reader for label string bytes that live outside
// heap object contents (.rodata literals). In-process this is an
// addrspace.ProcessReader; offline it is a reader over the bundle's
// saved read-only segments. nil disables the fallback, in which case
// literal labels may fail with StringMissingError — identical to the
// DisableProcessMemoryReader path.
//
// extraWarnings are appended to the response diagnostics (e.g. the
// "process memory reader unavailable..." phrasing when no extra reader
// could be provided).
func AnalyzeDump(
	ctx context.Context,
	r io.Reader,
	ra io.ReaderAt,
	extra addrspace.Reader,
	extraWarnings []string,
	req Request,
	opts Options,
) (*Response, error) {
	return analyzeDump(ctx, r, ra, DefaultLabelRecoverer{}, extra, extraWarnings, req, opts)
}

// analyzeDump is AnalyzeDump with an injectable LabelRecoverer so
// (*Computer).Compute keeps its test seam.
func analyzeDump(
	ctx context.Context,
	r io.Reader,
	ra io.ReaderAt,
	recoverer LabelRecoverer,
	extra addrspace.Reader,
	extraWarnings []string,
	req Request,
	opts Options,
) (*Response, error) {
	if verr := ValidateRequest(&req, opts); verr != nil {
		return nil, verr
	}
	session, err := loadSnapshot(ctx, r, ra, recoverer, extra, extraWarnings, opts)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	return session.Query(ctx, req)
}

func parseAndRecoverLabels(
	ctx context.Context,
	r io.Reader,
	ra io.ReaderAt,
	recoverer LabelRecoverer,
	extra addrspace.Reader,
	extraWarnings []string,
	opts Options,
) (*heapsnapshot.HeapSnapshot, heaplabels.Result, Diagnostics, error) {
	if recoverer == nil {
		recoverer = DefaultLabelRecoverer{}
	}
	parseRegion := trace.StartRegion(ctx, "memusage/parse")
	snap, resolver, err := heapdump.ParseLazyContents(r, ra, heapdump.Options{Context: ctx, Strict: true, MaxMemRangeBytes: opts.MaxMemRangeBytes, KeepPointerOffsets: opts.KeepReferenceProvenance})
	parseRegion.End()
	if err != nil {
		return nil, heaplabels.Result{}, Diagnostics{}, &ParseFailedError{Cause: err}
	}

	if err := ctx.Err(); err != nil {
		return nil, heaplabels.Result{}, Diagnostics{}, err
	}

	// Decode labels first so an unsupported runtime can short-circuit
	// before the (expensive) graph build.
	//
	// Back the structural read Memory with the lazy resolver so we do
	// not retain ~the workload heap worth of object content bytes in
	// the Go heap. The decoder fetches bytes from ra on demand.
	heapMem := heaplabels.NewMemoryFromReader(resolver)
	labelsRegion := trace.StartRegion(ctx, "memusage/labels")
	var result heaplabels.Result
	if contextual, ok := recoverer.(ContextLabelRecoverer); ok {
		result, err = contextual.RecoverContext(ctx, snap, heapMem, extra)
	} else {
		result, err = recoverer.Recover(snap, heapMem, extra)
	}
	labelsRegion.End()
	if err != nil {
		return nil, heaplabels.Result{}, Diagnostics{}, fmt.Errorf("recover heap-native labels: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, heaplabels.Result{}, Diagnostics{}, err
	}
	diag := DiagnosticsFromHeapLabels(snap, result)
	diag.Warnings = append(diag.Warnings, extraWarnings...)
	return snap, result, diag, nil
}
