package memusage

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/NuperSu/bubblepprof/internal/addrspace"
	"github.com/NuperSu/bubblepprof/internal/heaplabels"
	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

type contextLabelRecoverer struct {
	fakeRecoverer
	cause  error
	called bool
}

func (r *contextLabelRecoverer) RecoverContext(ctx context.Context, _ *heapsnapshot.HeapSnapshot, _ *heaplabels.Memory, _ addrspace.Reader) (heaplabels.Result, error) {
	r.called = true
	return heaplabels.Result{}, r.cause
}

func TestParseAndRecoverLabelsPropagatesContextError(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			r := bytes.NewReader(minimalValidDump("amd64", "go1.26.3"))
			recoverer := &contextLabelRecoverer{cause: cause}
			_, _, _, err := parseAndRecoverLabels(context.Background(), r, r, recoverer, nil, nil, Options{})
			if !recoverer.called {
				t.Fatal("context-aware recovery was not called")
			}
			if !errors.Is(err, cause) {
				t.Fatalf("error = %v, want %v", err, cause)
			}
		})
	}
}
