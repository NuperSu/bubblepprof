# Known Limitations

## Runtime layout dependency

`runtime.g.labels` is a private field of the `runtime.g` struct. Its byte offset depends on the **Go release family and pointer size** (4 or 8 bytes). `bubblepprof` uses a static table of tested offsets. Because the offset is determined by Go's struct layout rules — not by the specific architecture — all 64-bit little-endian platforms share one entry per Go version, and all 32-bit little-endian platforms share another.

**Current verified support**: Go 1.24–1.27 runtime layout families with
little-endian 4-byte and 8-byte pointers. The existing cross-platform CI matrix
is confirmed passing, including Linux ARMv7 PIE tests under QEMU. See
[supported platforms and selected Go versions](releases.md#supported-platforms)
for runtime validation versus cross-compiled release targets. FreeBSD remains
best effort. Go 1.28 development builds use the `go1.28-devel` prefix. The
current offsets were verified on Linux amd64 and 386 at `3fabb12ed4`. The
analyzer also recognizes the verified layouts for `e59fbed6bc` and
`e203fe5746`. Other builds matching the prefix use the current offsets.
Verify those builds with `go run ./cmd/labeloffsetprobe` before using the
results, since development offsets can change between revisions.

On unsupported runtime layouts the endpoint returns `422 unsupported_runtime`
and does not proceed. New Go releases require layout verification and table
updates where necessary. A dedicated DWARF discovery system is outside the
current roadmap.

## Label string recovery

Ordinary pprof label strings created with `pprof.Labels("key", "value")` may have their byte content stored in the executable's read-only data segment rather than in heap objects. The heap dump alone does not contain those bytes.

`bubblepprof` recovers those bytes using an in-process reader:

- **Linux**: `/proc/self/mem`.
- **FreeBSD**: `/proc/self/mem` when procfs is mounted. When procfs is absent (the FreeBSD default), the reader falls back to the on-disk ELF executable. That fallback reads PT_LOAD segments at their static `Vaddr` values, so it is **only correct for non-PIE binaries** — a PIE binary would have a randomized runtime load bias that the ELF fallback does not correct. FreeBSD support therefore requires either procfs mounted at `/proc` or a non-PIE build; otherwise literal-string labels return `string_missing`.
- **macOS**: current executable Mach-O segments with ASLR slide correction.
- **Windows** (including Wine): current executable PE sections with ASLR slide correction.

When the reader is unavailable or disabled (`DisableProcessMemoryReader=true`), literal-allocated label strings return `string_missing`.

The external analyser recovers the same bytes from the bundle's read-only segment snapshot, which the target captures with the same per-platform reader — so the platform constraints above apply at capture time on the target, not on the analysing machine. A bundle without a rodata snapshot yields `string_missing` for literal labels.

Heap-allocated label strings (e.g., from `strings.Clone("value")`) do not require the process reader and work on all platforms.

## Shallow sizes only

`reachable_bytes` is the **sum of shallow sizes** of heap objects reachable from matched goroutine roots. Each object is counted once. The size is the object's own footprint; it excludes the transitive size of everything it points to.

Two goroutines sharing a large buffer each reach the full buffer. The endpoint reports overlap with global or system roots separately. Use `compare`, `top`, and `exclusive` to measure sharing between ordinary goroutines and exclusive reachability within the modeled graph.

## Stack objects

The heap dump includes stack frame bytes and pointer slots from the frame's
argument and local-variable maps. It omits the precise maps that the garbage
collector uses for address-taken variables allocated on the stack. A heap
allocation reachable only through such a variable can be missing from the
modeled graph. This can affect reachable, exclusive, and shared results.

The analyzer counts unresolved pointer slots that point into a captured frame
of the same goroutine. Snapshot metadata reports the count as
`StackFramePointerTargets` and adds a warning when the count is positive.
pprof exports carry the warning in their comments. Query responses include a
`warnings` field when the analyzer sees such slots in a matching goroutine or
in a system goroutine used for the overlap calculation. The count describes
observed slots. The coverage limit still applies at zero.

## Global and system overlap is not subtracted

Objects reachable from both a matched goroutine and from global roots (data segment, BSS, finalizers) or system goroutines are included in `reachable_bytes` **and** reported in `global_overlap_bytes` / `system_overlap_bytes`. The endpoint does not automatically attribute shared objects to one owner.

Subtracting global or system overlap does not establish exclusive reachability: other ordinary goroutines may also reach the objects. Exclusive reachability requires comparing against all other modeled roots. Go does not provide object ownership.

Go heap dumps include the main executable's data and BSS roots and record
finalizers. They omit globals in dynamically loaded Go plugins and the roots
held by registered `runtime.AddCleanup` callbacks. Those omissions can lower
reported global overlap and increase reported exclusive reachability. Query
responses, snapshot metadata, and pprof comments state this coverage limit
for all captures.

## Stop-the-world cost

`runtime/debug.WriteHeapDump` stops all goroutines for the duration of the heap dump. On large heaps this pause can be seconds. Both `/debug/memusage` and `/debug/memusage/bundle` trigger it, so neither endpoint is suitable for frequent polling in production. Use them for on-demand diagnostics, not continuous monitoring. The external analyser moves the parsing and graph-build cost off the target; the stop-the-world pause remains.

Each endpoint holds an exclusive lock while a request runs; concurrent callers receive `429 Too Many Requests`. When both endpoints are mounted via `Register`, they share one lock.

## Disk I/O

The heap dump is written to a temporary file in the OS default temp directory. A large heap requires proportional disk space. The file is deleted after parsing, but the deletion is best-effort and may leave a stale file if the process crashes during a request.

## Sensitive data exposure

A heap dump may contain any data currently in memory: secrets, keys, tokens, tenant data. `/debug/memusage` exposes aggregate numbers derived from it; `/debug/memusage/bundle` hands out the dump itself plus read-only program memory. Protect both endpoints with the same network-level and authentication controls you apply to `/debug/pprof`.

## ELF reader and offline use

The offline ELF reader (`internal/addrspace.ELFReader`) reads string bytes from executable load segments. It works reliably only for **non-PIE / non-ASLR** binaries: PIE binaries are loaded at a randomized base address at runtime, so static ELF `Vaddr` values do not match the addresses recorded in a heap dump captured from a running process.

The normal Linux, macOS, and Windows in-process readers are not affected by this limitation because they correct to live runtime addresses. The FreeBSD in-process reader is also unaffected when procfs is mounted (`/proc/self/mem` reads live virtual memory directly). However, when procfs is unavailable on FreeBSD, the reader falls back to the on-disk ELF — the same static-`Vaddr` path as `addrspace.ELFReader` — and is then subject to the same PIE restriction: it works correctly only for non-PIE binaries.

## System goroutine classification

System goroutines (GC workers, finalizer goroutine, `g0`, `gsignal`, background scavenger, etc.) are excluded from label matching by default. Classification is heuristic: goroutines with no user-visible pprof labels and whose stack frames start in known runtime packages are treated as system goroutines.

The heuristic may misclassify unusual goroutines. Set `IncludeSystemGoroutines: true` in `MemUsageOptions` to include all goroutines in label matching.

## Interface field records

The heap dump format defines `iface` (non-empty interface) and `eface` (empty interface) field kinds. `bubblepprof` decodes the data word of each such field as a candidate pointer and lets the graph resolver drop any value that does not map to a known heap object. This is safe because the data word of a live interface in a stopped-world snapshot is always a valid live address when non-nil — static-storage values (e.g., small integers via `convT64`) and stack-allocated boxes will be dropped by the resolver rather than producing false edges.

For current Go runtime versions (1.24+), the dump writer emits
`fieldKindPtr` from GC bitmaps. The parser reads interface data words from
those ordinary pointer slots, and the `InterfaceFieldsDecoded` counters
remain zero. Interface values held in address-taken stack variables are
subject to the [stack-object coverage limit](#stack-objects).

## Interior pointer resolution

The heap dump records pointer fields as raw virtual addresses. When a pointer targets the interior of an object (e.g., a pointer to the second element of an array), `bubblepprof` resolves it to the enclosing object. This is correct for GC reachability but means that a single large array is attributed as one unit, not per-element.

## Capture and analysis controls

See [capture reliability](capture-reliability.md) for scratch directories,
advisory free-space checks, cooldown, post-capture heap limits, streaming artifact
limits, validated downloads, and cancellation boundaries. The runtime dump
cannot be interrupted. These controls do not guarantee a maximum pause or
reserve disk capacity.
