#!/usr/bin/env bash
# Run from any directory. Requires Go, curl, and an available loopback port.
set -euo pipefail
cd "$(dirname "$0")/../.."
out="${WEBHOOK_OUT:-$PWD/dist/webhook-retries}"
addr="${WEBHOOK_ADDR:-127.0.0.1:6061}"
mkdir -p "$out"
go build -o "$out/webhook-retries" ./examples/webhook_retries
go build -o "$out/bubblepprof" ./cmd/bubblepprof
pid=""
cleanup() {
  if [[ -n "$pid" ]]; then
    kill -INT "$pid" 2>/dev/null || true
    wait "$pid" || true
    pid=""
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

for mode in broken fixed; do
  args=()
  if [[ "$mode" == fixed ]]; then args+=( -copy-retry-payload ); fi
  "$out/webhook-retries" -addr "$addr" "${args[@]}" >"$out/$mode.log" 2>&1 &
  pid=$!
  ready=false
  for ((attempt=0; attempt<100; attempt++)); do
    if ! kill -0 "$pid" 2>/dev/null; then
      cat "$out/$mode.log" >&2
      exit 1
    fi
    if curl --fail --silent --max-time 2 "http://$addr/status" >"$out/$mode-status.json"; then
      if [[ "$(cat "$out/$mode-status.json")" == *"\"pid\":$pid,"* ]]; then
        ready=true
        break
      fi
    fi
    sleep 0.1
  done
  if [[ "$ready" != true ]]; then
    echo "Example did not become ready; see $out/$mode.log" >&2
    exit 1
  fi
  "$out/bubblepprof" fetch "http://$addr" -o "$out/$mode.tar"
  cleanup
  "$out/bubblepprof" top "$out/$mode.tar" --by tenant --sort exclusive >"$out/$mode-tenants.txt"
  "$out/bubblepprof" top "$out/$mode.tar" --by stage --sort exclusive >"$out/$mode-stages.txt"
  "$out/bubblepprof" export "$out/$mode.tar" --labels service=webhooks \
    --format json -o "$out/$mode-service.json"
  for by in tenant stage; do
    "$out/bubblepprof" export "$out/$mode.tar" --labels service=webhooks \
      --pprof-mode paths --by "$by" -o "$out/$mode-by-$by.pb.gz"
  done
  for tenant in acme globex; do
    "$out/bubblepprof" export "$out/$mode.tar" --labels "tenant=$tenant,stage=retry" \
      --pprof-mode paths -o "$out/$mode-$tenant-retry.pb.gz"
    "$out/bubblepprof" export "$out/$mode.tar" --labels "tenant=$tenant,stage=retry" \
      --format json -o "$out/$mode-$tenant-retry.json"
  done
  "$out/bubblepprof" explain "$out/$mode.tar" --labels tenant=acme,stage=retry \
    --top 3 --path-objects 1 --by tenant >"$out/$mode-explain.txt"
done
"$out/bubblepprof" diff "$out/broken.tar" "$out/fixed.tar" --by tenant >"$out/diff.txt"
cat "$out/broken-tenants.txt"
cat "$out/fixed-tenants.txt"
echo "Start in GoLand with $out/broken-by-tenant.pb.gz, then compare $out/fixed-by-tenant.pb.gz."
echo "Reports, captures, and the updated CLI are in $out."
