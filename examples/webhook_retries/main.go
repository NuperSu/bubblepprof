// webhook_retries demonstrates diagnosing request bodies kept reachable by a
// tenant's retry workers. See README.md for capture, export, and GoLand steps.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"runtime"
	"runtime/pprof"
	"strconv"
	"sync"
	"time"

	"github.com/NuperSu/bubblepprof/pkg/bubblepprof"
)

const (
	bodyBytes  = 1 << 20
	retryBytes = 32
	shards     = 2
)

// Real services share immutable routing/schema data across their workers.
// A global reference intentionally makes this cache shared with outside roots.
var routingCache = make([]byte, 8<<20)

type retryJob struct {
	eventID int
	payload []byte
}

type retryQueue struct {
	jobs   []retryJob
	routes []byte
}

func main() {
	addr := flag.String("addr", "127.0.0.1:6060", "HTTP address for capture, standard pprof, and /status")
	copyPayload := flag.Bool("copy-retry-payload", false, "fix the bug by copying the small retry payload")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()

	// Initialize inside each worker. Neither main, the HTTP handlers, nor a
	// service-wide registry retains pointers to its retry queue or request body.
	// Passing a whole App containing every queue would make all tenants reach
	// every queue, defeating this example's intentionally separate data paths.
	var wg sync.WaitGroup
	ready := make(chan struct{})
	for _, tenant := range []string{"acme", "globex", "initech"} {
		backlog := 4
		if tenant == "acme" {
			backlog = 64 // This tenant's webhook destination is having an outage.
		}
		for shard := 0; shard < shards; shard++ {
			launch(ctx, &wg, tenant, "retry", shard, func(ctx context.Context) {
				runRetryWorker(ctx, ready, backlog/shards, *copyPayload)
			})
			<-ready
		}
		launch(ctx, &wg, tenant, "request", 0, func(ctx context.Context) {
			runRequestWorker(ctx, ready)
		})
		<-ready
	}

	mux := http.NewServeMux()
	bubblepprof.Register(mux)
	mux.Handle("/debug/pprof/", http.DefaultServeMux)
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			ProcessID   int            `json:"pid"`
			Ready       bool           `json:"ready"`
			CopyPayload bool           `json:"copy_retry_payload"`
			Backlog     map[string]int `json:"retry_jobs"`
		}{os.Getpid(), true, *copyPayload, map[string]int{"acme": 64, "globex": 4, "initech": 4}})
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	log.Printf("ready: http://%s; copy-retry-payload=%t; 72 failed deliveries, 32 useful bytes each", listener.Addr(), *copyPayload)
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Printf("serve: %v", err)
		stop()
	}
	stop()
	wg.Wait()
}

func launch(parent context.Context, wg *sync.WaitGroup, tenant, stage string, shard int, work func(context.Context)) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		pprof.Do(parent, pprof.Labels("service", "webhooks", "tenant", tenant,
			"stage", stage, "shard", strconv.Itoa(shard)), work)
	}()
}

// readWebhookBody is deliberately the same allocation site for every tenant.
// Allocation profiling locates this function; reachability labels identify
// which tenant and stage still reference the buffers after request handling.
//
//go:noinline
func readWebhookBody(eventID int) []byte {
	body := make([]byte, bodyBytes)
	for i := range body {
		body[i] = byte(eventID + i)
	}
	return body
}

// enqueueRetry models storing a small delivery envelope after a failed POST.
// Limiting slice capacity alone (body[:retryBytes:retryBytes]) would still keep
// the entire backing array reachable. The fix must copy into a new allocation.
func enqueueRetry(q *retryQueue, eventID int, copyPayload bool) {
	body := readWebhookBody(eventID)
	payload := body[:retryBytes]
	if copyPayload {
		payload = append([]byte(nil), payload...)
	}
	q.jobs = append(q.jobs, retryJob{eventID: eventID, payload: payload})
}

// runRetryWorker keeps a bounded backlog while a destination is unavailable.
// The fixture is preloaded and attempts never succeed, so a capture taken at
// any time after /status is ready sees the same application payloads.
//
//go:noinline
func runRetryWorker(ctx context.Context, ready chan<- struct{}, backlog int, copyPayload bool) {
	q := &retryQueue{jobs: make([]retryJob, 0, backlog), routes: routingCache}
	for i := 0; i < backlog; i++ {
		enqueueRetry(q, i, copyPayload)
	}
	ready <- struct{}{}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var checksum byte
	for {
		select {
		case <-ctx.Done():
			runtime.KeepAlive(q)
			return
		case <-ticker.C:
			// Stand in for failed network retries, without external services or
			// fresh allocations. No new jobs accumulate during investigation.
			for _, job := range q.jobs {
				checksum ^= job.payload[0] ^ q.routes[job.eventID%len(q.routes)]
			}
			runtime.KeepAlive(checksum)
		}
	}
}

// runRequestWorker represents the healthy request path with a small scratch
// buffer. It does not reference the retry queues or other tenants' state.
//
//go:noinline
func runRequestWorker(ctx context.Context, ready chan<- struct{}) {
	scratch := make([]byte, 256<<10)
	routes := routingCache
	ready <- struct{}{}
	<-ctx.Done()
	runtime.KeepAlive(scratch)
	runtime.KeepAlive(routes)
}
