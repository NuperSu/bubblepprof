# Algorithm: POST /debug/memusage

Each call to `/debug/memusage` runs the following algorithm.

## Overview

The endpoint answers: *how much heap is reachable from non-system goroutines whose pprof labels match this selector?*

It answers from a single consistent snapshot: labels and heap graph come from the same stopped-world heap dump.

The pipeline runs in two settings with identical semantics: in-process for `POST /debug/memusage`, and out of process when the `bubblepprof` CLI analyses a capture bundle served by `GET /debug/memusage/bundle`. The only difference is the string-body source in step 4: the live process reader in-process, the bundle's read-only segment snapshot externally.

## Pipeline

### Step 1 — Validate the request

Parse the JSON body. Reject requests with:
- missing or empty `labels` map (`400 empty_labels`)
- too many label entries (`400 too_many_labels`)
- empty label key (`400 empty_label_key`)
- key or value exceeding configured byte limits (`400 label_*_too_long`)

Validation checks request structure without heap activity.

### Step 2 — GC (optional)

If `GCBeforeHeapDump` is enabled (the default), `runtime.GC()` runs to reduce dead objects in the dump. This does not affect correctness, only the size of the snapshot.

### Step 3 — Capture and parse a heap dump

`runtime/debug.WriteHeapDump` stops all goroutines and serializes the entire heap to a temporary file. The stop-the-world pause is proportional to live heap size.

`heapdump.ParseLazyContents` records each object's byte range in the dump
file. Small objects use a temporary buffer for pointer decoding. The parser
reads large payloads in bounded chunks and uses their field lists to fetch
pointer slots through `io.ReaderAt`. The label decoder also reads object
bytes on demand through the content resolver.

After all processing, the temporary file is deleted.

### Step 4 — Open the process string-body reader

An in-process reader is opened to recover string literal bytes that live in the executable's read-only data segment rather than inside heap objects. The reader is platform-specific:

- **Linux / FreeBSD**: `/proc/self/maps` is parsed for readable mappings; `/proc/self/mem` is opened for random reads. FreeBSD falls back to ELF rodata when procfs is unavailable.
- **macOS**: the current executable's Mach-O segments are parsed and read with ASLR slide correction.
- **Windows** (including Wine): the current executable's PE sections are parsed and read with ASLR slide correction.

In the external analyser, this step reads the bundle's saved read-only segments instead: the target snapshots the same per-platform ranges at capture time, and the analyser serves them through an equivalent reader keyed by the original virtual addresses.

If no string-body reader is available (unsupported platform, access denied, `DisableProcessMemoryReader` set, or a bundle without a rodata snapshot), the analysis continues with heap-object contents only and adds a warning. Literal-allocated labels may later fail with `string_missing`.

### Step 5 — Decode pprof labels and look up the runtime layout

The heap dump parameters contain the exact Go build version and pointer size. The label decoder uses these to consult a static table of verified `runtime.g.labels` field offsets.

If no entry exists for the current Go version and pointer size (GOARCH is diagnostic only; lookup is by Go version, pointer size, and endianness), the decoder marks every goroutine as unsupported and the endpoint returns `422 unsupported_runtime` before building the object graph.

When the layout is known, for each goroutine record in the heap dump:

1. Read the `runtime.g` address from the goroutine record.
2. Apply the verified field offset to locate the `labels` pointer.
3. Follow the pointer chain through the `runtime/pprof` label map structure to recover key/value pairs.
4. Read string bytes through a composite reader:
   - heap dump object contents first (for heap-allocated label strings),
   - process memory reader second (for string literals in read-only program memory).

Label decoding runs before graph construction. Any label-decode failure makes the match set non-authoritative: an undecodable goroutine might also carry the requested labels, so even a partial match count is not returned as a 200 response. Missing label string bytes return `422 string_missing`. Other structural label recovery failures (e.g. `g_object_missing`, `malformed`) return `422 label_recovery_failed`.

### Step 6 — Build the structural object graph

`snapshotgraph.Build` converts the parsed heap dump into a process-wide directed graph:

- **Nodes**: one per heap object, indexed by `ObjectID`.
- **Edges**: pointer fields within objects pointing to other objects (interior pointers resolved to the owning object).
- **Goroutine roots**: pointers from each goroutine's stack frames, scheduler
  context, and defer records. The dump enumerates stack and heap defers, so
  a stack record can link to a heap record that contributes to reachability.
- **Global roots**: data segment, BSS segment, finalizer queues — shared across the entire process.

This step builds the graph without computing reachability. Snapshot metadata
reports structural counts such as heap objects, edges, and roots. Reachability
counts appear in the results of queries that compute them.

If an unresolved frame pointer lands in a captured frame of the same
goroutine, the analyzer reports possible incomplete
[stack-object coverage](limitations.md#stack-objects). The dump omits the
pointer maps that describe fields in address-taken stack variables.

### Step 7 — Select matched goroutines

Walk all non-system goroutines (those not identified as GC workers, finalizer goroutines, g0, etc.). A goroutine is selected if its recovered label set contains **every** key/value pair in the request selector. Extra labels on the goroutine are allowed.

If no goroutines match, the endpoint returns a successful `200` response with `matched_goroutines: 0` and `reachable_bytes: 0`.

### Step 8 — Single BFS from the union of matched roots

`snapshotgraph.ReachableFromContext` performs one breadth-first search
starting from the union of all matched goroutines' root sets. The walk
checks the request context while reading roots and following edges.

Cost: O(reachable objects + reachable edges), bounded by the subgraph reachable from the selected goroutines, not the total process heap.

### Step 9 — Compute global and system overlap

If there are global roots, the analyzer walks from the global root set. Its
intersection with the goroutine-reachable set yields `global_overlap_*`.

If system goroutines are excluded (the default), a third BFS runs from system goroutine roots to compute `system_overlap_*`.

Both overlap walks and the total calculations check for cancellation. A
reusable snapshot caches only completed global and system reachable sets.

These overlaps are reported separately. They are not subtracted from `reachable_bytes` because the endpoint reports reachability from the selected goroutines as a fact, not an exclusive attribution.

### Step 10 — Sum sizes and return JSON

Iterate the reachable object set, summing `Object.Size` (the shallow size of each heap object as reported by the runtime). Return a `200` JSON response.
A `warnings` field reports detected stack-object references among the goroutines
used for the selection and system overlap.

## Why labels and heap graph come from the same snapshot

`runtime/debug.WriteHeapDump` stops the world. Both `runtime.g.labels` pointers and heap object graphs are serialized at exactly the same instant. There is no time-skew between "which goroutines were running job X" and "what was on the heap at that time."

Earlier prototype approaches used a separately captured `goroutine.pprof` for label recovery. That approach is rejected: `goroutine.pprof` is captured at a different runtime moment and may not match the heap dump, producing incorrect attribution.

Process address space reads (Step 4) access only memory-mapped read-only segments. The string bytes at those addresses are immutable (string literals in Go are immutable), so reading them after the heap dump is consistent.

## Concurrency control

The endpoint uses a mutex to ensure only one heap dump runs at a time. Concurrent callers receive `429 Too Many Requests`.

## Complexity summary

| Step | Cost |
|---|---|
| Layout lookup | O(1) |
| Heap dump capture | O(live heap) — stop-the-world |
| Label decode | O(goroutines × labels) |
| Graph build | Sort address ranges and resolve pointer slots using those indexes |
| BFS from matched roots | O(reachable objects + reachable edges) |
| Overlap BFS | O(global-reachable + system-reachable) |
| Size sum | O(reachable objects) |

Heap dump capture usually dominates the cost through its stop-the-world pause and disk I/O.
