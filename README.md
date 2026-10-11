# bubblepprof

`bubblepprof` is a Go heap-reference analyzer that reports reachable, exclusive, and shared memory per **pprof bubble** — a group of goroutines that share the same [`runtime/pprof`](https://pkg.go.dev/runtime/pprof) labels.

Start with the [getting-started guide](docs/getting-started.md), then follow the
[worker, shared-cache, growth, and pprof workflows](docs/investigations.md).
See [capture controls](docs/capture-reliability.md) and
[portable releases and supported platforms](docs/releases.md).

## Project status

The required features in roadmap phases 0–6 are complete, and the existing
cross-platform CI matrix is confirmed passing, including the Linux ARM PIE
pprof export fix. [v0.3.0](https://github.com/NuperSu/bubblepprof/releases/tag/v0.3.0)
is the first release of the completed roadmap, with portable CLI archives and
checksums. See [completion status and future work](docs/project-status.md).

It works in two modes:

- **In-process**: `POST /debug/memusage` captures and analyses a heap dump inside the profiled process and returns JSON.
- **External analyser** (gops/pprof style): `GET /debug/memusage/bundle` streams a cheap capture bundle from the target; the `bubblepprof` CLI runs the same analysis out of process, so the target pays only for the stop-the-world dump, not for parsing or graph traversal.

## What it does

The standard Go profiling tools (`net/http/pprof`, `runtime/pprof`) answer process-level questions: total heap size, allocation hotspots, goroutine count. They do not answer per-workload questions like "how much heap is my `tenant=acme` checkout job holding right now?"

`bubblepprof` answers that question via a single endpoint:

```
POST /debug/memusage
```

It captures a heap dump, recovers pprof labels from goroutine runtime state, and returns the shallow size of all heap objects reachable from goroutines whose labels match your selector.

## How it differs from net/http/pprof

| | `net/http/pprof` | `bubblepprof` |
|---|---|---|
| Unit | process | label-selected goroutine group |
| Question | where are allocations coming from? | how much heap is reachable from job/tenant X? |
| Mechanism | sampling (allocs/heap) | stop-the-world heap dump + BFS |
| Requires standard pprof labels? | no | yes (without labels the endpoint always returns 0 matches) |
| Capture/query cost | low-cost sampled profiles | stop-the-world capture; saved-snapshot queries reuse the graph within a session |

## Install

```bash
go get github.com/NuperSu/bubblepprof@latest
go mod tidy
```

The module path is `github.com/NuperSu/bubblepprof`; the public API lives in `github.com/NuperSu/bubblepprof/pkg/bubblepprof`. There is nothing to install beyond `go get` — no codegen, no cgo, no extra runtime dependency.

For the external analyser CLI:

```bash
go install github.com/NuperSu/bubblepprof/cmd/bubblepprof@latest
```

## Registering the endpoints

```go
import "github.com/NuperSu/bubblepprof/pkg/bubblepprof"

mux := http.NewServeMux()
bubblepprof.Register(mux) // mounts /debug/memusage and /debug/memusage/bundle
```

`Register` makes the two endpoints share one single-flight gate (each triggers a stop-the-world heap dump, so only one runs at a time). To mount just one of them, use `RegisterMemUsage(mux)` or `RegisterBundle(mux)`.

For custom options:

```go
h := bubblepprof.MemUsageHandlerWithOptions(bubblepprof.MemUsageOptions{
    DisableGCBeforeHeapDump: false, // default: GC before dump
})
mux.Handle(bubblepprof.MemUsagePath, h)
```

## Labeling work

Use the standard [`runtime/pprof`](https://pkg.go.dev/runtime/pprof) API. No bubblepprof wrapper is required.

```go
import (
    "context"
    "runtime/pprof"
)

pprof.Do(ctx, pprof.Labels("job", "42", "tenant", "acme"), func(ctx context.Context) {
    runJob(ctx)
})
```

For long-lived goroutines, stamp labels at goroutine start:

```go
go func() {
    ctx := pprof.WithLabels(parent, pprof.Labels("role", "worker", "tenant", t))
    pprof.SetGoroutineLabels(ctx)
    runWorker(ctx)
}()
```

## Querying memory usage

```bash
# How much heap do tenant=acme goroutines hold?
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"tenant":"acme"}}' | jq .
```

Multiple labels narrow the match (AND semantics):

```bash
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"tenant":"acme","tier":"enterprise"}}' | jq .
```

## Response fields

Success (`200 OK`):

```json
{
  "labels": {"tenant": "acme"},
  "matched_goroutines": 3,
  "reachable_objects": 18420,
  "reachable_bytes": 73400320,
  "global_overlap_objects": 12,
  "global_overlap_bytes": 49152,
  "system_overlap_objects": 3,
  "system_overlap_bytes": 12288
}
```

| Field | Meaning |
|---|---|
| `matched_goroutines` | Number of non-system goroutines whose labels contained every requested key/value pair |
| `reachable_objects` | Heap objects reachable from the union of matched goroutine roots (single BFS) |
| `reachable_bytes` | Sum of shallow sizes of those objects |
| `global_overlap_objects` | Objects in `reachable_objects` that are also reachable from global/data/bss roots |
| `global_overlap_bytes` | Bytes for those globally shared objects |
| `system_overlap_objects` | Objects shared with system/background goroutines |
| `system_overlap_bytes` | Bytes for those system-shared objects |

Diagnostic fields (`go_version`, `goarch`, `warnings`) appear on error responses only, not on successful measurements.

Error (`422 Unprocessable Entity`):

```json
{
  "error": "heap-native pprof label recovery is unsupported for this Go runtime (go1.25 arm64)",
  "code": "unsupported_runtime",
  "go_version": "go1.25",
  "goarch": "arm64",
  "warnings": []
}
```

The `code` field distinguishes failure modes:

| Code | Meaning |
|---|---|
| `unsupported_runtime` | No known `runtime.g.labels` layout for this Go version / arch |
| `string_missing` | Label structures found but key/value string bytes unavailable (e.g. literal labels on a platform without a process reader) |
| `label_recovery_failed` | Heap-native label decode failed for other structural reasons (e.g. `g_object_missing`, `malformed`) |
| `capture_failed` | Could not write the heap dump |
| `parse_failed` | Heap dump could not be parsed |
| `busy` | Another request is already running |

## External analyser mode

In-process analysis allocates roughly the workload's live heap again (transiently) inside the profiled process. When that is unacceptable — large heaps, tight memory limits — move the analysis out of process: the target serves a **bundle** and the CLI does the rest.

```bash
# One step: fetch a bundle from the target and analyse it
bubblepprof memusage http://127.0.0.1:6060 -labels tenant=acme

# Or two steps: save the bundle, analyse it later (or elsewhere)
bubblepprof fetch http://127.0.0.1:6060 -o app.tar
bubblepprof memusage app.tar -labels tenant=acme,tier=enterprise

# Use -label repeatedly when a label value contains a comma
bubblepprof memusage app.tar -label tenant=acme -label note=a,b

# Render the same measurement as stable key/value text
bubblepprof memusage app.tar -labels tenant=acme -format text

# List exact label sets and goroutine counts without building the heap graph
bubblepprof bubbles app.tar
```

`memusage` defaults to the same JSON (and the same error codes) as
`POST /debug/memusage`; `-format text` is available for shell-oriented output.
`bubbles` only parses the dump and recovers labels, so it can inventory the
available exact label sets without graph construction or reachability.

A bundle is a plain tar stream containing:

- `heap.dump` — `runtime/debug.WriteHeapDump` output (reachability + label structures);
- `rodata/*` — a snapshot of the target's read-only memory segments, so ordinary string-literal labels like `pprof.Labels("job", "42")` can be recovered out of process (their bytes live in `.rodata`, not the heap);
- `meta.json` — format version, capture time, producer, runtime info.

When the rodata snapshot is unavailable on the target platform, the bundle remains analysable and literal labels surface as `string_missing` — exactly like the in-process endpoint with `DisableProcessMemoryReader`.

On the target, only `debug.WriteHeapDump` (stop-the-world) plus file streaming runs; no parsing, no graph build. The endpoint accepts `?gc=0|1` to override the pre-dump GC per request.

## Running the demo

```bash
go run ./examples/order_pipeline
```

Then in another terminal:

```bash
# Query memory held by the atlas-bikes tenant aggregator
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"tenant":"atlas-bikes"}}' | jq .

# Query memory held by notification workers
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"component":"async","role":"notification_worker"}}' | jq .

# A missing label returns zero matches, not an error
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"tenant":"nonexistent"}}' | jq .
```

The example also exposes `/debug/pprof` and `/stats`:

```bash
curl http://127.0.0.1:6060/stats
go tool pprof http://127.0.0.1:6060/debug/pprof/heap
```

## Diagnose a retry backlog in GoLand (`webhook_retries`)

This example simulates a tenant outage: retry workers store 32-byte slices that
keep entire 1 MiB request bodies reachable. Generate before/after captures and
importable profiles with:

```sh
bash examples/webhook_retries/capture.sh
```

Open `dist/webhook-retries/broken-by-tenant.pb.gz` in GoLand and select
`reachable_space`: Acme's branch dominates. Then inspect
`broken-acme-retry.pb.gz` with `exclusive_space` to find the retry workers and
their large backing arrays. Compare `fixed-by-tenant.pb.gz` after copying the
small envelopes. Objects reached by multiple tenants appear once in a separate
shared branch.

The freshly built CLI can group any paths export by an existing label:

```sh
dist/webhook-retries/bubblepprof export dist/webhook-retries/broken.tar \
  --labels service=webhooks --pprof-mode paths --by tenant -o by-tenant.pb.gz
```

See the [incident walkthrough](examples/webhook_retries/README.md) for the
diagnosis, grouping semantics, source fix, native rankings, and expected results.
This requires the updated checkout; published v0.3.0 has summary export only.

## Load-test example (`profiler_load`)

`profiler_load` is a stress test that sustains a large number of labeled goroutines
and a configurable resident heap, giving `/debug/memusage` meaningful bytes to attribute
to each bubble.

```bash
# Default: 768 workers, 160 MiB pinned resident heap
go run ./examples/profiler_load

# Heavier load: 1024 workers, 500 MiB pinned heap, 2-minute run
go run ./examples/profiler_load -mem-mb 500 -workers 1024 -duration 2m
```

Six worker types are distributed round-robin — each carries a `role` label,
a `pool` label (`compute`, `memory`, or `pipeline`), and a `shard` label:

```bash
# Heap reachable from all compute workers (cpu-hash + sorter)
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"pool":"compute"}}' | jq .

# Heap reachable from allocator workers (high churn pool)
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"role":"allocator"}}' | jq .

# Heap reachable from heap-scan workers (resident heap visible from matched roots)
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"role":"heap-scan"}}' | jq .

# Pipeline workers (channel producers + mutex consumers)
curl -s -X POST http://127.0.0.1:6060/debug/memusage \
  -H 'Content-Type: application/json' \
  -d '{"labels":{"pool":"pipeline"}}' | jq .
```

The process prints goroutine count, heap stats, and ops/sec every two seconds.
Use it to stress-test label recovery and reachability performance on realistic heap sizes.

## Multi-tenant example (`log_ingest`)

`log_ingest` models a multi-tenant in-memory log ingester (Loki / Cortex / Mimir flavor),
the canonical place where "how much heap is tenant X holding right now?" is a real
operational question. It is the example that best shows what bubblepprof is *for*.

```bash
# Default: ~736 MiB live (24 ingesters * 24 MiB private + 160 MiB shared dictionary)
go run ./examples/log_ingest

# Heavier:
go run ./examples/log_ingest -tenants 8 -shards 4 -dict-mb 256
```

One long-lived ingester goroutine per `(tenant, stream, shard)` keeps references to a ring of
in-memory log chunks held **only on its own stack** — no chunk is shared between workloads.
Every ingester also references a single process-wide interned-label dictionary, which is the
main intentionally shared bulk allocation. Runtime and library structures can also
contribute sharing and global overlap. Labels form a six-dimension hierarchy you
can drill through:

```
service = log-ingester
tenant  = atlas-bikes | globex | initech | umbrella-corp | ...
stream  = app | nginx | kernel | audit | ...
region  = us-east | eu-west | ap-south
tier    = enterprise | standard
shard   = 0..shards-1
```

In this deliberately isolated example, subtracting global overlap approximates the chunk
memory. In general this difference is not exclusive memory: other goroutines can still
reach these objects. As you add
labels the match narrows, `reachable_bytes` shrinks with it, and `global_overlap_bytes`
(the shared dictionary) stays roughly constant:

```bash
# Everything tenant=atlas-bikes holds, across all its streams and shards:
curl -s -XPOST 127.0.0.1:6060/debug/memusage -d '{"labels":{"tenant":"atlas-bikes"}}' | jq .

# Same question answered out of process via the external analyser:
bubblepprof memusage http://127.0.0.1:6060 -labels tenant=atlas-bikes

# Narrow to one stream, then one shard — reachable falls, global_overlap holds steady:
curl -s -XPOST 127.0.0.1:6060/debug/memusage -d '{"labels":{"tenant":"atlas-bikes","stream":"app"}}' | jq .
curl -s -XPOST 127.0.0.1:6060/debug/memusage -d '{"labels":{"tenant":"atlas-bikes","stream":"app","shard":"0"}}' | jq .

# Cross-cutting views that don't follow the tenant axis at all:
curl -s -XPOST 127.0.0.1:6060/debug/memusage -d '{"labels":{"region":"eu-west"}}'  | jq .
curl -s -XPOST 127.0.0.1:6060/debug/memusage -d '{"labels":{"tier":"enterprise"}}' | jq .

# Everything: global_overlap ~= dictionary size, reachable ~= all chunks + dictionary:
curl -s -XPOST 127.0.0.1:6060/debug/memusage -d '{"labels":{"service":"log-ingester"}}' | jq .
```

Example progression (small run, `-dict-mb 32 -ring 8 -chunk-kb 256`), reading
`matched / reachable / global_overlap / difference` in MiB:

```
{tenant:atlas-bikes}              -> 4 / 41 / 33 /  8
{tenant:atlas-bikes,stream:app}   -> 2 / 37 / 33 /  4
{...,stream:app,shard:0}          -> 1 / 35 / 33 /  2
{tier:enterprise}                 -> 8 / 49 / 33 / 16
{service:log-ingester}            -> all / 57 / 33 / 24
```

The example sets **no** finalizers on chunks (a finalizer would make an object a global root
and pollute per-tenant attribution) — which is exactly what keeps `reachable − global_overlap`
close to the chunk total in this example. Interface data-word reachability is fully preserved for current Go
versions (1.24+): the runtime's GC bitmap already emits interface data words as ordinary
pointer slots, so no concrete-type restriction is needed on the data path.

## Security and performance

`/debug/memusage` is equivalent in sensitivity to `/debug/pprof/heap`. Every call:

- stops all goroutines (`runtime/debug.WriteHeapDump`),
- writes a full heap dump to a temporary file,
- reads the file back, and
- deletes the temporary file.

Latency is proportional to live heap size. Concurrent callers receive `429 Too Many Requests`.

`/debug/memusage/bundle` hands out the full heap dump and read-only program memory of the process — the same data exposure as `/debug/pprof` heap and goroutine dumps combined.

**Protect both endpoints with the same controls you apply to `/debug/pprof`.** Do not expose them to untrusted callers.

## Current limitations

See [`docs/limitations.md`](docs/limitations.md) for a complete list. Key points:

- Stable runtime layout families are **Go 1.24–1.27**, with little-endian 32-bit and 64-bit pointer widths. The cross-platform CI matrix is confirmed passing. See [supported platforms and CI versions](docs/releases.md#supported-platforms) for runtime coverage and cross-compiled release targets. Gotip layouts are experimental and revision-sensitive; unknown layouts return `unsupported_runtime`.
- Ordinary string literal labels are recovered via the in-process reader on Linux, macOS, FreeBSD, and Windows. On FreeBSD specifically, recovery requires *either* procfs mounted at `/proc` (the reader uses `/proc/self/mem`) *or* a non-PIE binary (the reader falls back to the on-disk ELF; PIE would shift the runtime addresses and break that fallback). On other platforms — or on FreeBSD when neither condition holds — literal labels return `string_missing`.
- Sizes are **shallow** (the object itself, not transitive) and counts are **BFS-reachable** from the matched goroutine roots, not total process heap.
- Global and system overlap is reported separately; it is not subtracted automatically.

## Development tools

```bash
# Probe runtime.g.labels offset; prints a pasteable runtimelayout.TableEntry
go run ./cmd/labeloffsetprobe

# Run all tests
go test ./...

# Vet
go vet ./...
```

## License

BSD 3-Clause. See [LICENSE](LICENSE).

## Measurement definitions

`reachable_bytes` sums the recorded shallow sizes of the distinct heap objects reachable
from the union of matching goroutine roots. Each object is counted once per query,
including through cycles, duplicate references, and interior pointers.

`global_overlap_bytes` sums the intersection with objects reachable from data, bss,
otherroot, finalizer, and queued-finalizer roots. `system_overlap_bytes` sums the
intersection with system/background goroutine reachability; it is zero when system
goroutines participate in matching via `-include-system`, preserving existing behavior.
These intersections can overlap each other. Separate selectors can reach the same
objects, so their totals are not additive. Neither subtraction establishes ownership
or exclusivity relative to all other goroutines.

## Reuse one offline snapshot

Prepare a batch of existing AND label selectors in `queries.json`:

```json
[
  {"labels": {"tenant": "atlas-bikes"}},
  {"labels": {"tenant": "globex"}},
  {"labels": {"tenant": "atlas-bikes", "role": "ingester"}}
]
```

```bash
bubblepprof explore capture.tar -queries queries.json
```

The JSON response includes `results` in request order, capture metadata, parser and
resolved graph counts, label recovery statistics, warnings, unresolved reference
counts, and sorted label key/value groups with goroutine IDs. An empty array `[]`
reports metadata and labels without querying. Decode failures produce explicit
query errors and a nonzero exit status rather than a misleading zero match.

One session parses and builds the graph once. It retains objects, references,
goroutine roots, global roots and available root provenance, recovered labels,
and diagnostics. It lazily caches only global and system reachability, keeping
cache memory bounded independently of the number of selectors. Closing the session
releases the graph and cached sets; extracted bundle files are needed only during
loading. The internal session API is experimental.

Capture identity uses the existing bundle timestamp and producer metadata. Go version
and architecture come from the authoritative heap dump parameters. New bundles include available application build information and capture settings;
older version-1 bundles leave these fields unknown. Validation status `parsed`
means the parser accepted the dump; `diagnostics_present` calls for inspection of the
warnings, label recovery, and unresolved reference counters. Neither status guarantees
that all process references were represented by the runtime dump.

### Multi-bubble reachability

```sh
bubblepprof top capture.tar --by tenant --sort shared
bubblepprof compare capture.tar --a tenant=atlas-bikes --b tenant=globex
bubblepprof exclusive capture.tar --labels tenant=atlas-bikes
bubblepprof shared capture.tar --a tenant=atlas-bikes --b tenant=globex --limit 20
```

Use `--format json` for capture metadata, diagnostics, object counts, and byte
counts. Ranking distinguishes exclusive reachability, sharing with other bubbles,
and overlap with globals, system, and ungrouped roots. Pairwise comparison reports
exact differences, intersection, and union, including overlapping goroutine
selections. Shared-object listings include IDs, addresses, sizes, and reference
counts. Group totals are not additive and do not imply ownership.

See [multi-bubble analysis](docs/multi-bubble-analysis.md) for selector syntax,
root definitions, detailed categories, limits, and reusable session behavior.

### Inspect objects and explain references

```sh
bubblepprof objects capture.tar --labels tenant=atlas-bikes --sort size --limit 20
bubblepprof explain capture.tar --labels tenant=atlas-bikes --object 0xc000890000
bubblepprof explain capture.tar --a tenant=atlas-bikes --b tenant=globex --object 0xc000890000 --by tenant
bubblepprof explain capture.tar --labels tenant=atlas-bikes --top 20 --by tenant
```

Object reports include shallow sizes, reference counts, exclusive/shared
classification, root/group relationships, and a size distribution for the full
selected set. Explanations show bounded witness paths, with available pointer
slot offsets and stack metadata. Aggregate mode ranks reachable, shared, and
exclusive objects and explains representative examples. Use `--format json`
for structured output and snapshot diagnostics.

A witness proves reachability; removing one reference need not free the object.
See [object inspection and explanations](docs/object-inspection.md) for shared
object workflows, output limits, search budgets, and provenance details.

### Compare captures

```sh
bubblepprof diff before.tar after.tar --by tenant
bubblepprof diff before.tar after.tar --a tenant=atlas-bikes --b tenant=globex --format json
```

See [snapshot comparisons](docs/snapshot-diff.md) for shared/exclusive deltas,
structural summaries, compatibility checks, and exact JSON byte deltas.

### Export reachability to pprof

```sh
bubblepprof export capture.tar --labels tenant=atlas-bikes --format pprof -o reachable.pb.gz
go tool pprof -top -sample_index=shared_space reachable.pb.gz

# Object reference hierarchy for imported profiler views, including GoLand
bubblepprof export capture.tar --labels tenant=atlas-bikes --pprof-mode paths -o paths.pb.gz
```

See [pprof interoperability](docs/pprof-interop.md) for optional standard profile
capture, sampled allocation evidence, JSON reports, and Pyroscope validation.
The default export uses synthetic summary frames. Opt-in `--pprof-mode paths`
adds representative goroutines, stack-root functions, objects, and pointer
offsets, with one sample per reachable object and the same exact totals.
Both views are synthetic reference representations, not allocation stacks.
Paths mode requires building the updated source; it is not in the published
v0.3.0 binaries. See the [GoLand fixture and validation](docs/pprof-paths-validation.md).
