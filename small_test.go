package feedback

import (
	"fmt"
	"sort"
	"testing"
)

func mustBuild(t *testing.T, tickets []Ticket, links []EdgeRef) *Assembler {
	t.Helper()
	a, err := NewFromTickets(tickets, links)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return a
}

func linkRefs(pairs ...[2]string) []EdgeRef {
	out := make([]EdgeRef, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, EdgeRef{A: p[0], B: p[1]})
	}
	return out
}

func ticketsWithoutDevice(ids ...string) []Ticket {
	out := make([]Ticket, 0, len(ids))
	for _, id := range ids {
		out = append(out, Ticket{ID: id})
	}
	return out
}

func deviceTickets(devices map[string]string) []Ticket {
	out := make([]Ticket, 0, len(devices))
	for id, dev := range devices {
		out = append(out, Ticket{ID: id, Device: dev})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func assertGroupsEqual(t *testing.T, label string, got, want []Group) {
	t.Helper()
	if !GroupsEqual(got, want) {
		t.Fatalf("%s:\n got  %v\n want %v", label, groupsString(got), groupsString(want))
	}
}

func groupsString(g []Group) string {
	s := ""
	for _, x := range g {
		s += fmt.Sprintf("{rep=%s members=%v dev=%s} ", x.Rep, x.Members, x.Device)
	}
	return s
}

func findGroup(groups []Group, id string) (Group, bool) {
	for _, g := range groups {
		for _, m := range g.Members {
			if m == id {
				return g, true
			}
		}
	}
	return Group{}, false
}

// TestUnlinkBridgeSplitsOnlyAffectedComponent checks that removing a real
// bridge splits the component and that only the affected component is rebuilt.
func TestUnlinkBridgeSplitsOnlyAffectedComponent(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c", "d", "e")
	links := linkRefs([2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"d", "e"})
	a := mustBuild(t, tickets, links)
	// A pre-existing unrelated component {d,e} must not be rebuilt by a split
	// in {a,b,c}. ComponentsRebuilt counts fresh construction and split sides.
	before := a.Metrics().ComponentsRebuilt

	v, err := a.Unlink("a", "b")
	if err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if v != 2 {
		t.Fatalf("version = %d, want 2", v)
	}
	got := a.Groups()
	want := []Group{
		{Rep: "a", Members: []string{"a"}},
		{Rep: "b", Members: []string{"b", "c"}},
		{Rep: "d", Members: []string{"d", "e"}},
	}
	assertGroupsEqual(t, "after bridge removal", got, want)

	rebuilt := a.Metrics().ComponentsRebuilt - before
	if rebuilt != 2 {
		t.Fatalf("rebuilt %d components for split, want exactly 2 (one per side)", rebuilt)
	}
	scans := a.Scans()
	if len(scans) != 1 {
		t.Fatalf("scans = %d, want 1", len(scans))
	}
	// From a the scan finds only {a}; from b it finds {b,c} with one edge.
	// The unrelated component {d,e} is never visited.
	if scans[0].ScannedNodes != 3 || scans[0].ScannedEdges != 1 {
		t.Fatalf("unexpected scan: %+v", scans[0])
	}
}

// TestUnlinkInCycleDoesNotSplit checks that an edge inside a cycle is not a
// bridge: the graph stays one component, no repartition happens.
func TestUnlinkInCycleDoesNotSplit(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c", "d")
	links := linkRefs([2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"c", "a"}, [2]string{"c", "d"})
	a := mustBuild(t, tickets, links)
	before := a.Metrics().ComponentsRebuilt

	v, err := a.Unlink("a", "b")
	if err != nil {
		t.Fatalf("unlink: %v", err)
	}
	got := a.Groups()
	want := []Group{{Rep: "a", Members: []string{"a", "b", "c", "d"}}}
	assertGroupsEqual(t, "cycle stays connected", got, want)
	if a.Root("d") != "a" {
		t.Fatalf("root(d) = %q, want a", a.Root("d"))
	}
	if rebuilt := a.Metrics().ComponentsRebuilt - before; rebuilt != 0 {
		t.Fatalf("rebuilt %d components, want 0 for a non-splitting unlink", rebuilt)
	}
	scans := a.Scans()
	if len(scans) != 1 {
		t.Fatalf("scans = %d, want 1", len(scans))
	}
	// The scan starts at a and reaches b via c; the unrelated tail d is also
	// in the component, so the scan visits all 4 nodes and all 3 edges.
	if scans[0].ScannedNodes != 4 || scans[0].ScannedEdges != 3 {
		t.Fatalf("cycle scan = %+v, want 4 nodes / 3 edges", scans[0])
	}
	_ = v
}

// TestUnlinkAlternativeChain covers "循环替代链": a component with an
// alternative path survives the removal, then a later removal does split.
func TestUnlinkAlternativeChain(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c", "d", "e")
	links := linkRefs(
		[2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"c", "d"},
		[2]string{"d", "e"}, [2]string{"e", "a"}, // outer cycle
		[2]string{"a", "c"}, // chord
	)
	a := mustBuild(t, tickets, links)

	if _, err := a.Unlink("a", "b"); err != nil {
		t.Fatalf("unlink a-b: %v", err)
	}
	if _, err := a.Unlink("e", "a"); err != nil {
		t.Fatalf("unlink e-a: %v", err)
	}
	// Path b-c-d-e remains plus the chord a-c: still one component.
	assertGroupsEqual(t, "after two cycle removals", a.Groups(),
		[]Group{{Rep: "a", Members: []string{"a", "b", "c", "d", "e"}}})

	if _, err := a.Unlink("c", "d"); err != nil {
		t.Fatalf("unlink c-d: %v", err)
	}
	// Now e hangs off d only; removing c-d isolates d-e? d-e still connects,
	// so {d,e} splits from {a,b,c}.
	assertGroupsEqual(t, "after bridge removal", a.Groups(), []Group{
		{Rep: "a", Members: []string{"a", "b", "c"}},
		{Rep: "d", Members: []string{"d", "e"}},
	})
}

// TestConflictBatchRollsBack checks that a batch is all-or-nothing and the
// error names the first conflicting link with the two current representatives.
func TestConflictBatchRollsBack(t *testing.T) {
	tickets := deviceTickets(map[string]string{"a": "m1", "b": "m1", "c": "m2", "d": "m2"})
	links := linkRefs([2]string{"a", "b"}, [2]string{"c", "d"})
	a := mustBuild(t, tickets, links)
	beforeGroups := a.Groups()
	beforeVersion := a.Version()

	// First op succeeds (removes a-b), second op merges dev1 into dev2.
	_, err := a.Apply([]Op{UnlinkOp("a", "b"), LinkOp("a", "c")}, nil)
	if err == nil {
		t.Fatal("expected device conflict")
	}
	ce, ok := err.(*ConflictError)
	if !ok {
		t.Fatalf("want ConflictError, got %T: %v", err, err)
	}
	if ce.Index != 1 {
		t.Fatalf("conflict index = %d, want 1 (first failing link)", ce.Index)
	}
	if ce.RepA != "a" || ce.RepB != "c" {
		t.Fatalf("representatives = %q,%q want a,c", ce.RepA, ce.RepB)
	}
	if got := a.Version(); got != beforeVersion {
		t.Fatalf("version advanced to %d on failed batch, want %d", got, beforeVersion)
	}
	assertGroupsEqual(t, "rollback restored grouping", a.Groups(), beforeGroups)
}

// TestBatchIncludesDeletedNode checks a batch that deletes then links.
func TestBatchIncludesDeletedNode(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c")
	links := linkRefs([2]string{"a", "b"})
	a := mustBuild(t, tickets, links)
	before := a.Groups()

	_, err := a.Apply([]Op{DeleteTicketOp("b"), LinkOp("b", "c")}, nil)
	if err == nil {
		t.Fatal("expected failure linking a deleted ticket")
	}
	// Rollback must restore b and the group.
	assertGroupsEqual(t, "delete rollback", a.Groups(), before)
	if !a.isLiveForTest("b") {
		t.Fatal("b should be live after rollback")
	}

	// Deleting and linking other live nodes in the same batch is fine.
	if _, err := a.Apply([]Op{DeleteTicketOp("b"), LinkOp("c", "a")}, nil); err != nil {
		t.Fatalf("batch: %v", err)
	}
	assertGroupsEqual(t, "after delete+link", a.Groups(), []Group{
		{Rep: "a", Members: []string{"a", "c"}},
	})
}

func (a *Assembler) isLiveForTest(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.live(id)
}

// TestUnverifiedProposalDoesNotLink covers "only mutually verified links are
// effective".
func TestUnverifiedProposalDoesNotLink(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b")
	a := mustBuild(t, tickets, nil)
	no := false
	if _, err := a.Apply([]Op{{Kind: OpLink, A: "a", B: "b", Verified: &no}}, nil); err != nil {
		t.Fatalf("proposal: %v", err)
	}
	assertGroupsEqual(t, "proposal is not a grouping", a.Groups(), []Group{
		{Rep: "a", Members: []string{"a"}},
		{Rep: "b", Members: []string{"b"}},
	})
	if len(a.PendingLinks()) != 1 {
		t.Fatalf("pending = %v, want one proposal", a.PendingLinks())
	}

	// A verified link for the same pair promotes it.
	if _, err := a.Link("a", "b"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	assertGroupsEqual(t, "verified link merges", a.Groups(), []Group{
		{Rep: "a", Members: []string{"a", "b"}},
	})
	if len(a.PendingLinks()) != 0 {
		t.Fatalf("pending should be cleared, got %v", a.PendingLinks())
	}
	// Once verified, the proposal can no longer be withdrawn as a proposal:
	// unlinking the pair removes the effective link.
	if _, err := a.Unlink("a", "b"); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	assertGroupsEqual(t, "unlink removes verified edge", a.Groups(), []Group{
		{Rep: "a", Members: []string{"a"}},
		{Rep: "b", Members: []string{"b"}},
	})
}

// TestHistoricalViewsSnapshotEachVersion covers historical root/member queries.
func TestHistoricalViewsSnapshotEachVersion(t *testing.T) {
	tickets := deviceTickets(map[string]string{"a": "m1", "b": "m1", "c": "m1", "d": "m2"})
	links := linkRefs([2]string{"a", "b"}, [2]string{"b", "c"})
	a := mustBuild(t, tickets, links)

	v2, _ := a.Unlink("a", "b")
	v3, _ := a.Unlink("b", "c")

	view1, err := a.View(1)
	if err != nil {
		t.Fatalf("view 1: %v", err)
	}
	// Only the linked component {a,b,c} exists; d is a separate ticket and
	// therefore a singleton group.
	if len(view1.Groups) != 2 {
		t.Fatalf("view1 = %v, want {a,b,c} plus singleton d", view1.Groups)
	}
	if g, ok := findGroup(view1.Groups, "c"); !ok || g.Rep != "a" || len(g.Members) != 3 {
		t.Fatalf("view1 group(c) = %+v, want rep a with 3 members", g)
	}
	if root := view1.Root("c"); root != "a" {
		t.Fatalf("view1 root(c) = %q, want a", root)
	}

	view2, _ := a.View(v2)
	if root := view2.Root("c"); root != "b" {
		t.Fatalf("view2 root(c) = %q, want b", root)
	}
	if root := view2.Root("a"); root != "a" {
		t.Fatalf("view2 root(a) = %q, want a", root)
	}

	view3, _ := a.View(v3)
	for _, id := range []string{"a", "b", "c"} {
		if g, ok := findGroup(view3.Groups, id); !ok || len(g.Members) != 1 {
			t.Fatalf("view3 should have %s singleton: %v", id, view3.Groups)
		}
	}
	if root := view3.Root("b"); root != "b" {
		t.Fatalf("view3 root(b) = %q, want b", root)
	}

	// Snapshot immutability: mutating the live graph must not touch v1.
	// (a and d carry different devices, so merge something legal instead.)
	if _, err := a.AddTicketAndLink(Ticket{ID: "e", Device: "m2"}, "d", "e"); err != nil {
		t.Fatalf("link d-e: %v", err)
	}
	again, _ := a.View(1)
	assertGroupsEqual(t, "view1 unchanged", again.Groups, view1.Groups)

	if _, err := a.View(99); err == nil {
		t.Fatal("expected error for unknown version")
	}
}

// TestStaleRepresentativeAndDeletion covers a deleted representative.
func TestStaleRepresentativeAndDeletion(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c")
	links := linkRefs([2]string{"a", "b"}, [2]string{"b", "c"})
	a := mustBuild(t, tickets, links)

	if got := a.Root("c"); got != "a" {
		t.Fatalf("root = %q, want a", got)
	}
	if _, err := a.Apply([]Op{DeleteTicketOp("a")}, nil); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got := a.Root("c"); got != "b" {
		t.Fatalf("after deleting rep root = %q, want b", got)
	}
	if got := a.Root("a"); got != "" {
		t.Fatalf("root of deleted = %q, want empty", got)
	}
	// Historical version still reports the old representative.
	old, _ := a.View(1)
	if got := old.Root("a"); got != "a" {
		t.Fatalf("historical root(a) = %q, want a", got)
	}
	// Re-adding a deleted ticket is refused.
	if _, err := a.Apply([]Op{AddTicketOp(Ticket{ID: "a", Device: "m2"})}, nil); err == nil {
		t.Fatal("expected deleted ticket to stay deleted")
	}
}
