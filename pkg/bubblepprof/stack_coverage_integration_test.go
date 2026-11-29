package bubblepprof

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NuperSu/bubblepprof/internal/memusage"
	"github.com/NuperSu/bubblepprof/internal/offline"
	"github.com/NuperSu/bubblepprof/internal/snapshotgraph"
)

func TestStackObjectCoverageWarning(t *testing.T) {
	if testing.Short() {
		t.Skip("live heap dump")
	}
	const label = "stack-object-coverage"
	stop := make(chan struct{})
	done := make(chan struct{})
	startReachabilityWorker(t, label, stop, func(ready chan<- struct{}, stop <-chan struct{}) {
		defer close(done)
		holdStackObject(ready, stop)
	})
	defer func() {
		close(stop)
		<-done
	}()

	req := memusage.Request{Labels: map[string]string{"case": label}}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, MemUsagePath, strings.NewReader(`{"labels":{"case":"stack-object-coverage"}}`))
	MemUsageHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", recorder.Code, recorder.Body.String())
	}
	var result memusage.Response
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.MatchedGoroutines == 0 || !slices.Contains(result.Warnings, snapshotgraph.StackObjectCoverageWarning) {
		t.Fatalf("expected a matching worker and stack object warning, got %+v", result)
	}
	if !slices.Contains(result.Warnings, memusage.GlobalRootCoverageWarning) {
		t.Fatalf("expected global root coverage warning, got %v", result.Warnings)
	}

	ctx := context.Background()
	snapshot, err := offline.LoadBundle(ctx, captureBundle(t), memusage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	metadata := snapshot.Metadata()
	if metadata.Graph.StackFramePointerTargets == 0 || !slices.Contains(metadata.Warnings, snapshotgraph.StackObjectCoverageWarning) {
		t.Fatalf("expected stack object warning in bundle metadata, got %v", metadata.Warnings)
	}
	if !slices.Contains(metadata.Warnings, memusage.GlobalRootCoverageWarning) {
		t.Fatalf("expected global root coverage warning in bundle metadata, got %v", metadata.Warnings)
	}
	for _, mode := range []string{"summary", "paths"} {
		profile, err := snapshot.ExportPprof(ctx, req, memusage.PprofOptions{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(profile.Comments, snapshotgraph.StackObjectCoverageWarning) {
			t.Errorf("expected stack object warning in %s profile, got %v", mode, profile.Comments)
		}
		if !slices.Contains(profile.Comments, memusage.GlobalRootCoverageWarning) {
			t.Errorf("expected global root coverage warning in %s profile, got %v", mode, profile.Comments)
		}
	}
}

type stackObjectHolder struct{ data []byte }

//go:noinline
func holdStackObject(ready chan<- struct{}, stop <-chan struct{}) {
	holder := stackObjectHolder{data: make([]byte, reachabilityPayloadSize)}
	parkWithStackObject(ready, stop, &holder)
}

//go:noinline
func parkWithStackObject(ready chan<- struct{}, stop <-chan struct{}, holder *stackObjectHolder) {
	close(ready)
	for {
		select {
		case <-stop:
			runtime.KeepAlive(holder.data)
			return
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}
