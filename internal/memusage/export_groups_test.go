package memusage

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/pprof/profile"
)

func TestPprofGroupPartitions(t *testing.T) {
	s := inspectionFixture(t)
	defer s.Close()
	// Include the unlabeled worker in the selection, but retain missing tenant
	// as a distinct group. System goroutines remain outside the selection.
	for _, gid := range []uint64{1, 2, 3} {
		if s.labels[gid] == nil {
			s.labels[gid] = map[string]string{}
		}
		s.labels[gid]["service"] = "demo"
	}
	req := Request{Labels: map[string]string{"service": "demo"}}
	ctx := context.Background()
	plain, err := s.ExportPprof(ctx, req, PprofOptions{Mode: "paths"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{
		0: `group "tenant"="a" only`, 1: `group "tenant"="b" only`,
		2: `shared across "tenant" groups`, 3: `shared across "tenant" groups`,
		4: `group "tenant"="a" only`, 5: `shared across "tenant" groups`,
		6: `group "tenant"="a" only`,
	}
	for _, missing := range []bool{true, false} {
		if !missing {
			// Empty values must not collide with a missing label.
			s.labels[3]["tenant"] = ""
		}
		bucket := `group missing label "tenant" only`
		if !missing {
			bucket = `group "tenant"="" only`
		}
		isolated, err := s.exportGroups(ctx, s.analysis.Goroutines[2:3], "tenant")
		if err != nil || isolated[5] != bucket {
			t.Fatal("missing and empty values collide", isolated, err)
		}
		p, err := s.ExportPprof(ctx, req, PprofOptions{Mode: "paths", By: "tenant"})
		if err != nil {
			t.Fatal(err)
		}
		p, err = profile.ParseData(profileBytes(t, p))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(profileTotals(p), profileTotals(plain)) || len(p.Sample) != len(want) {
			t.Fatal("grouping changed coverage or metrics", profileTotals(p))
		}
		seen := map[int]bool{}
		for _, sample := range p.Sample {
			id, _ := strconv.Atoi(sample.Label["bubblepprof.object_id"][0])
			if seen[id] || !strings.Contains(sampleNames(sample), want[id]) {
				t.Fatal("wrong group or duplicate", id, sampleNames(sample))
			}
			seen[id] = true
			loc := sample.Location[len(sample.Location)-2]
			if loc.Line[0].Function.Name != "[bubblepprof reference] "+want[id] {
				t.Fatal("group is not immediately under selection")
			}
		}
		again, err := s.ExportPprof(ctx, req, PprofOptions{Mode: "paths", By: "tenant"})
		if err != nil || !reflect.DeepEqual(profileBytes(t, p), profileBytes(t, again)) {
			t.Fatal("non-deterministic grouped export", err)
		}
	}
	// A key absent everywhere produces one missing-label branch, not an empty
	// profile. A narrower selection must not include B's membership.
	for _, tc := range []struct {
		req  Request
		by   string
		name string
	}{
		{req, "absent", `group missing label "absent" only`},
		{selector("a"), "tenant", `group "tenant"="a" only`},
	} {
		p, err := s.ExportPprof(ctx, tc.req, PprofOptions{Mode: "paths", By: tc.by})
		if err != nil {
			t.Fatal(err)
		}
		for _, sample := range p.Sample {
			if !strings.Contains(sampleNames(sample), tc.name) {
				t.Fatal(sampleNames(sample))
			}
		}
	}
	if _, err := s.ExportPprof(ctx, req, PprofOptions{By: "tenant"}); err == nil {
		t.Fatal("summary accepted grouping")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.exportGroups(ctx, s.analysis.Goroutines, "tenant"); err == nil {
		t.Fatal("group traversal ignored cancellation")
	}
}
