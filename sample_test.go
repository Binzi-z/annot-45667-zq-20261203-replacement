package feedback

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRunSample exercises the exact task/sample.json payload.
func TestRunSample(t *testing.T) {
	path := filepath.Join("task", "sample.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("sample not found: %v", err)
	}
	s, err := ParseSample(data)
	if err != nil {
		t.Fatalf("parse sample: %v", err)
	}
	rep, err := RunSample(s)
	if err != nil {
		t.Fatalf("run sample: %v", err)
	}

	if rep.FinalVersion != 2+len(rep.Transactions) {
		t.Fatalf("final version = %d, want %d", rep.FinalVersion, 2+len(rep.Transactions))
	}
	// All three tickets share model-1, so the triangle is legal and one group.
	if len(rep.InitialGroups) != 1 {
		t.Fatalf("initial groups = %v", rep.InitialGroups)
	}
	if len(rep.InitialGroups[0].Members) != 3 || rep.InitialGroups[0].Rep != "a" {
		t.Fatalf("initial group = %+v", rep.InitialGroups[0])
	}

	// The three tickets form a triangle. Removing a-b is a chord removal, not
	// a bridge: a still reaches b through c, so the grouping must not change.
	// This is the "撤销一条边只有当图真正分裂才重新分组" case.
	assertGroupsEqual(t, "sample after remove", rep.AfterRemove, rep.InitialGroups)

	if len(rep.Scan) != 1 || rep.Scan[0].Split {
		t.Fatalf("scan = %+v, want one non-split scan", rep.Scan)
	}
	if rep.Scan[0].ScannedNodes != 3 || rep.Scan[0].ScannedEdges != 2 {
		t.Fatalf("scan = %+v, want 3 nodes / 2 edges", rep.Scan[0])
	}

	// Revision txn 1 unlinks b-c, txn 2 links b-c (both stamped base 3, i.e.
	// cross-version submissions relative to the new head). Both are legal and
	// commit: b-c is removed, then restored, so the final graph is the a-c-b
	// path.
	for i, tr := range rep.Transactions {
		if !tr.OK() {
			t.Fatalf("transaction %d failed: %v", i, tr.Err)
		}
	}
	if len(rep.FinalGroups) != 1 || len(rep.FinalGroups[0].Members) != 3 {
		t.Fatalf("final groups = %v, want the single a-b-c group", rep.FinalGroups)
	}

	// Historical views: version 1 had the triangle; version 2 split it.
	view1, ok := viewAt(rep.History, 1)
	if !ok || len(view1.Groups) != 1 {
		t.Fatalf("history v1 = %+v", view1)
	}
	if root := view1.Root("c"); root != "a" {
		t.Fatalf("v1 root(c) = %q", root)
	}

	t.Logf("%s", PrintSampleReport(rep))
}

func viewAt(views []VersionView, v int) (VersionView, bool) {
	for _, x := range views {
		if x.Version == v {
			return x, true
		}
	}
	return VersionView{}, false
}
