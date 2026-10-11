# Diagnose a tenant's webhook retry backlog

**Question:** memory rose during a webhook destination outage. Which tenant and
which workers still reference those bytes, and which code should change?

This example simulates a multi-tenant webhook service. All tenants use the same
request-body allocation function, so an ordinary heap profile can identify the
allocation site without telling you which tenant's retry workers still reach
those buffers. bubblepprof supplies that reachability evidence.

## The incident

There are three tenants (`acme`, `globex`, `initech`), each with one request
worker and two retry workers. `acme` has 64 failed deliveries; the others have
four each. Every delivery initially reads a 1 MiB body. A failed delivery only
needs its first 32 bytes as a retry envelope, but the broken code queues:

```go
payload := body[:32] // Still references the whole 1 MiB backing array.
```

Thus 2 KiB of useful Acme envelopes keep 64 MiB of request backing arrays
reachable. Both retry shards contribute 32 MiB. This is a bounded simulation
of an outage backlog, not a continuously growing allocation load. Workers
periodically attempt simulated retries; no actual destination is contacted.
Startup preloads the backlog and `/status` becomes ready only when every worker
has its state. This makes investigation independent of capture timing.

All workers also reference an 8 MiB global routing cache. Request workers each
have a 256 KiB scratch buffer. Worker queues stay local to their goroutines;
HTTP handlers and service-wide registries have no pointers to them. Labels use
ordinary `runtime/pprof.Do`: `service`, `tenant`, `stage`, and `shard`.

## Generate importable profiles

Run from the repository checkout containing the new paths exporter. The
published v0.3.0 CLI does not have these options. Requires Go and curl:

```sh
bash examples/webhook_retries/capture.sh
```

The script builds the application and CLI, starts a loopback server on port
6061, waits for readiness, captures with GC, and stops the process. It repeats
with the fix enabled and writes everything under ignored `dist/webhook-retries/`.
Use `WEBHOOK_ADDR=127.0.0.1:7071` for another port and `WEBHOOK_OUT=/absolute/path`
for another output directory. Default live application payload is about 81 MiB;
capture temporarily needs additional memory and disk space.

Start with these files in GoLand:

| File | Investigation |
|---|---|
| `broken-by-tenant.pb.gz` | Which tenant has the largest separate reachable branch? |
| `broken-by-stage.pb.gz` | Is it the request path or retry workers? |
| `broken-acme-retry.pb.gz` | Which retry goroutines and reference paths reach the buffers? |
| `broken-globex-retry.pb.gz` | A healthy comparison using the same allocation code |
| `fixed-by-tenant.pb.gz` | Did copying the envelopes remove the large tenant branch? |
| `fixed-acme-retry.pb.gz` | Confirm the retry workers no longer reach 1 MiB bodies |

The directory also contains `broken.tar`, `fixed.tar`, native JSON exports,
tenant/stage rankings, `*-explain.txt`, `diff.txt`, and both binaries. No capture
or profile is committed to the repository.

## Read the GoLand flame graph

Open **`broken-by-tenant.pb.gz`** and select **`reachable_space`**. Immediately
under the service selection, expect siblings resembling:

```text
selection "service"="webhooks"
  group "tenant"="acme" only       ~64.25 MiB + queue metadata
  group "tenant"="globex" only      ~4.25 MiB + queue metadata
  group "tenant"="initech" only     ~4.25 MiB + queue metadata
  shared across "tenant" groups     ~8 MiB routing cache + common runtime data
```

The Acme branch is conspicuously wider. Expand it through the reachability
category, representative goroutine, and `root stack in main.runRetryWorker`.
The two retry goroutines each lead to 32 large backing-array leaves. Object
names show `shallow=1048576 bytes`; their incoming pointer offsets are slots in
the preceding queue allocation. The request worker's branch is much smaller.

Now open **`broken-by-stage.pb.gz`**: `stage=retry` dominates `stage=request`.
Open **`broken-acme-retry.pb.gz`**, choose **`exclusive_space`**, and inspect the
two retry workers without the shared routing cache dominating the view.
The question has narrowed from a process-wide increase to Acme's retry queues.

Grouping uses graph reachability, not the goroutine chosen for a representative
path. Each object contributes once to the whole profile. Objects reachable from
several selected tenant groups appear once in the shared branch. **The width of
an individual tenant branch excludes that inter-tenant shared set.** Use native
`top`/`compare` for each tenant's full, overlapping reachable total. A missing
group label has its own bucket; it is distinct from an empty label value.

The six metric types keep their original selection-wide meaning. In particular,
`exclusive_space` is exclusive to the entire selected set versus all outside
modeled roots; it does not become a per-tenant exclusivity calculation when
grouping is enabled. Shared caches can also be reached from globals. Separate
tenant exports are not additive. Representative paths and cumulative widths
do not establish object ownership or prove how many bytes a single deletion
would free. The frames are synthetic references, not observed calls.

## Connect an object to the bug

Use the bundled CLI against the same capture:

```sh
cli=dist/webhook-retries/bubblepprof
capture=dist/webhook-retries/broken.tar
"$cli" top "$capture" --by tenant --sort exclusive
"$cli" top "$capture" --by stage --sort exclusive
"$cli" objects "$capture" --labels tenant=acme,stage=retry --sort size --limit 10
"$cli" explain "$capture" --labels tenant=acme,stage=retry --top 3 --by tenant
```

The 8 MiB routing cache is shared; the 1 MiB backing arrays are exclusively
reachable from Acme's retry group. To inspect a particular leaf copied from
GoLand, use its address from this capture:

```sh
"$cli" explain "$capture" --labels tenant=acme,stage=retry --object 0xADDRESS --by tenant
```

The witness runs from `main.runRetryWorker` to the queue storage and backing
array. Where sampled allocation evidence is available, `explain` also names
`main.readWebhookBody` and `main.enqueueRetry`. Read those functions in
[main.go](main.go): the stored slice is tiny, but its backing array is large.
The exporter does not infer Go type/field names from pointer offsets, and the
reference flame graph does not supply allocation source navigation.

## Fix and confirm

The `-copy-retry-payload` flag changes enqueueing to:

```go
payload = append([]byte(nil), payload...)
```

It creates a separate 32-byte allocation, allowing the original body to become
unreachable after enqueueing. Reducing capacity with `body[:32:32]` would **not**
fix this. The script leaves the same 64/4/4 retry jobs active in both versions;
it changes how the envelopes are stored, rather than draining the backlog.

On a local Linux amd64 run, Acme retry **exclusive bytes** changed from
**67,111,264 to 4,448**. Exactly 64 one-MiB arrays disappeared, replaced by 64
32-byte envelopes; queue metadata accounts for the rest. Acme tenant exclusive
bytes changed from 67,373,408 to 266,592, including its unchanged request scratch
buffer. Counts, addresses, and incidental runtime bytes can vary by toolchain.
The routing cache remains shared and reachable after the fix.

Open the fixed profiles with the same sample type, and read `diff.txt`, or run:

```sh
"$cli" diff dist/webhook-retries/broken.tar dist/webhook-retries/fixed.tar --by tenant
```

Object addresses differ between processes; compare label-group measurements,
object-size distributions, and root functions. This workflow identifies a
reachable group, traces its references, changes the queue representation, and
checks the resulting reachable set.

## Run interactively instead

```sh
go run ./examples/webhook_retries -addr 127.0.0.1:6061
# In another terminal, using the freshly built CLI:
dist/webhook-retries/bubblepprof fetch http://127.0.0.1:6061 -o broken.tar
dist/webhook-retries/bubblepprof export broken.tar --labels service=webhooks \
  --pprof-mode paths --by tenant -o by-tenant.pb.gz
```

Stop with Ctrl+C. Restart with `-copy-retry-payload` for the fixed scenario.
Standard `/debug/pprof/heap` is available alongside bubblepprof. Investigate
allocation sites there and current reference paths in the reachability export.

## Local validation

The full Linux amd64 PIE and Linux 386 suites passed. The capture script also
ran with native amd64 and `GOARCH=386` binaries. The eight amd64 profiles were
parsed independently: all six metrics matched their native JSON reports, no
object IDs were duplicated, and Acme's 64 one-MiB backing-array samples were
absent after the fix. `go tool pprof` read the grouped profile successfully.
Regression checks cover group membership through shared/cyclic references,
missing versus empty labels, selector scope, deterministic output, cancellation,
and unchanged totals. Manual GoLand validation of these new grouped fixtures
awaits import.
