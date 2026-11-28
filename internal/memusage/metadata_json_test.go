package memusage

import (
	"context"
	"encoding/json"
	"testing"
)

func TestExportOmitsUncomputedWholeProcessReachabilityCounters(t *testing.T) {
	s := inspectionFixture(t)
	defer s.Close()
	report, err := s.Export(context.Background(), selector("a"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Metadata struct {
			Graph map[string]json.RawMessage `json:"graph"`
		} `json:"metadata"`
		Summary struct {
			Metrics map[string]Measure `json:"metrics"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GoroutineReachableObjects", "GlobalReachableObjects", "SharedByGoroutinesObjects", "UnreachableObjects"} {
		if _, ok := document.Metadata.Graph[key]; ok {
			t.Errorf("uncomputed graph counter %q serialized as available", key)
		}
	}
	if _, ok := document.Metadata.Graph["Objects"]; !ok {
		t.Fatal("structural graph counters were omitted")
	}
	if got := document.Summary.Metrics["reachable"]; got.Objects != 6 || got.Bytes != 1112 {
		t.Fatalf("computed selector result = %+v", got)
	}
}
