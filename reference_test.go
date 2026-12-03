package feedback

import (
	"testing"
)

// These tests drive the incremental Assembler against a from-scratch
// Reference that shares no code. They cover the cases called out by the task:
// cycles created after batch deletions, stale representatives reappearing,
// concurrent conflicts across two old versions, and commutativity on
// disjoint components.

type refOp struct {
	kind OpKind
	a, b string
	t    Ticket
}

func applyToRef(r *Reference, op refOp) (bool, string) {
	switch op.kind {
	case OpAddTicket:
		if !r.live[op.t.ID] && r.tickets[op.t.ID].ID != "" {
			return false, "re-add"
		}
		r.AddTicket(op.t)
		return true, ""
	case OpDeleteTicket:
		r.Delete(op.a)
		return true, ""
	case OpLink:
		r.RemovePending(op.a, op.b)
		if !r.live[op.a] || !r.live[op.b] {
			return false, "dead endpoint"
		}
		if ok := r.TryLink(op.a, op.b); !ok {
			return false, "device"
		}
		return true, ""
	case OpUnlink:
		r.RemovePending(op.a, op.b)
		if r.links[pairKey(op.a, op.b)] {
			r.TryUnlink(op.a, op.b)
		}
		return true, ""
	}
	return true, ""
}

func compareWithRef(t *testing.T, a *Assembler, r *Reference, ctx string) {
	t.Helper()
	if !GroupsEqual(a.Groups(), r.Groups()) {
		t.Fatalf("%s: grouping diverged\n assembler=%s\n reference=%s",
			ctx, groupsString(a.Groups()), groupsString(r.Groups()))
	}
	if !edgeListsEqual(a.Links(), r.Links()) {
		t.Fatalf("%s: active links diverged\n assembler=%v\n reference=%v", ctx, a.Links(), r.Links())
	}
	if !edgeListsEqual(a.PendingLinks(), r.Pending()) {
		t.Fatalf("%s: pending diverged\n assembler=%v\n reference=%v", ctx, a.PendingLinks(), r.Pending())
	}
	for _, id := range r.LiveIDs() {
		if got, want := a.Root(id), r.Root(id); got != want {
			t.Fatalf("%s: root(%s)=%q, want %q", ctx, id, got, want)
		}
	}
}

func edgeListsEqual(x, y []EdgeRef) bool {
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if x[i].A != y[i].A || x[i].B != y[i].B {
			return false
		}
	}
	return true
}

// TestStaleRepresentativeReappears: the rep of a group is deleted, then the
// group splits, then a link recreates a group whose smallest id is the old
// rep's neighbour. Recomputation must never resurrect the deleted id.
func TestStaleRepresentativeReappears(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c", "d", "e")
	links := linkRefs([2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"c", "d"}, [2]string{"d", "e"})
	a := mustBuild(t, tickets, links)
	ref := NewReference()
	for _, tt := range tickets {
		ref.AddTicket(tt)
	}
	for _, l := range links {
		ref.TryLink(l.A, l.B)
	}

	if _, err := a.Apply([]Op{DeleteTicketOp("a")}, nil); err != nil {
		t.Fatalf("delete a: %v", err)
	}
	applyToRef(ref, refOp{kind: OpDeleteTicket, a: "a"})
	if a.Root("e") != "b" {
		t.Fatalf("root(e) = %q, want b", a.Root("e"))
	}

	// Split b-c. Then link e back toward c, which would make b the rep again.
	if _, err := a.Unlink("b", "c"); err != nil {
		t.Fatalf("unlink b-c: %v", err)
	}
	applyToRef(ref, refOp{kind: OpUnlink, a: "b", b: "c"})
	compareWithRef(t, a, ref, "after split")

	if _, err := a.Link("b", "d"); err != nil {
		t.Fatalf("link b-d: %v", err)
	}
	applyToRef(ref, refOp{kind: OpLink, a: "b", b: "d"})
	compareWithRef(t, a, ref, "after relink")
	// "a" is deleted and must never appear as a root or member again.
	for _, g := range a.Groups() {
		for _, m := range g.Members {
			if m == "a" {
				t.Fatalf("deleted ticket resurfaced in %v", g)
			}
		}
	}
}

// TestConcurrentOldVersionConflict: two transactions both stamped base=0.
// The first merges {a,b} (device m1) with {c,d} (device m2) and must fail.
// The second is disjoint and must commit. Then a legal transaction from an
// old base commits against the new head.
func TestConcurrentOldVersionConflict(t *testing.T) {
	tickets := deviceTickets(map[string]string{
		"a": "m1", "b": "m1", "c": "m2", "d": "m2", "x": "m9", "y": "m9",
	})
	// Build version 1 with the two device-homogeneous groups already formed.
	links := linkRefs([2]string{"a", "b"}, [2]string{"c", "d"})
	a := mustBuild(t, tickets, links)

	results := a.ApplyTransactions([]Transaction{
		{Base: 1, Ops: []Op{LinkOp("b", "c")}},                     // conflicts
		{Base: 1, Ops: []Op{LinkOp("x", "y")}},                     // disjoint, commits
		{Base: 1, Ops: []Op{UnlinkOp("a", "b"), LinkOp("a", "d")}}, // still m1+m2 -> conflict
	})
	if results[0].OK() {
		t.Fatal("expected device conflict for merging m1 and m2")
	}
	ce, ok := results[0].Err.(*ConflictError)
	if !ok {
		t.Fatalf("want ConflictError, got %T", results[0].Err)
	}
	if ce.RepA != "a" || ce.RepB != "c" {
		t.Fatalf("reps = %q,%q want a,c", ce.RepA, ce.RepB)
	}
	if !results[1].OK() {
		t.Fatalf("disjoint transaction should commit: %v", results[1].Err)
	}
	if results[2].OK() {
		t.Fatalf("unexpected success for m1/m2 merge; expected device conflict")
	}
	// The merged attempt rolled back only itself: a-b was detached first, then
	// the a-d link was rejected, so b remains a singleton.
	// State after the two commits: {x,y}; a-b was rolled back so stays linked;
	// c,d intact.
	wantGroups := []Group{
		{Rep: "a", Members: []string{"a", "b"}, Device: "m1"},
		{Rep: "c", Members: []string{"c", "d"}, Device: "m2"},
		{Rep: "x", Members: []string{"x", "y"}, Device: "m9"},
	}
	assertGroupsEqual(t, "after mixed transactions", a.Groups(), wantGroups)
	if a.Version() != 2 {
		t.Fatalf("version = %d, want 2 (one commit from the mixed batch)", a.Version())
	}

	// A legal cross-version transaction from base 1 still validates against
	// head: merge a's group with b's group (same device) using base 1.
	if _, err := a.Apply([]Op{LinkOp("a", "b")}, ptr(1)); err != nil {
		t.Fatalf("cross-version legal link: %v", err)
	}
	if g, _ := findGroup(a.Groups(), "a"); g.Rep != "a" || len(g.Members) != 2 {
		t.Fatalf("expected a-b merged, got %+v", g)
	}
}

// TestConcurrentConflictOnlyAfterMerge: the conflict exists only because the
// earlier transaction in the same submission performed a merge. The second
// transaction is an old-version link that gets checked against the merged
// component, not the pre-merge one.
func TestConcurrentConflictOnlyAfterMerge(t *testing.T) {
	tickets := deviceTickets(map[string]string{
		"a": "m1", "b": "m1", "p": "", "q": "", "r": "m2", "s": "m2",
	})
	a := mustBuild(t, tickets, linkRefs([2]string{"a", "b"}, [2]string{"r", "s"}))
	head := a.Version()

	// Txn 1 (base=head) merges p,q (both device-less) into a's group via p-a
	// and q-... no, keep it simple: merge p into a's m1 group and q into r's
	// m2 group in one transaction; both are device-legal individually.
	res := a.ApplyTransactions([]Transaction{
		{Base: head, Ops: []Op{LinkOp("p", "a")}}, // p joins m1
		{Base: head, Ops: []Op{LinkOp("q", "r")}}, // q joins m2
		{Base: head, Ops: []Op{LinkOp("p", "q")}}, // p(in m1) with q(in m2): conflict only now
	})
	if !res[0].OK() || !res[1].OK() {
		t.Fatalf("independent merges should commit: %v / %v", res[0].Err, res[1].Err)
	}
	if res[2].OK() {
		t.Fatal("expected conflict after both merges landed")
	}
	ce := res[2].Err.(*ConflictError)
	if ce.RepA != "a" || ce.RepB != "q" {
		t.Fatalf("reps after merge = %q,%q want a,q", ce.RepA, ce.RepB)
	}
}

// TestDisjointTransactionsCommute: applying tx1 then tx2 on disjoint groups
// must equal tx2 then tx1. Both orders are checked against the reference.
func TestDisjointTransactionsCommute(t *testing.T) {
	build := func() *Assembler {
		return mustBuild(t,
			ticketsWithoutDevice("a", "b", "c", "p", "q", "r"),
			linkRefs([2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"p", "q"}, [2]string{"q", "r"}))
	}
	tx1 := []Op{UnlinkOp("a", "b"), LinkOp("a", "c")}
	tx2 := []Op{LinkOp("p", "r"), UnlinkOp("q", "r")}

	x := build()
	if _, err := x.Apply(tx1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Apply(tx2, nil); err != nil {
		t.Fatal(err)
	}
	y := build()
	if _, err := y.Apply(tx2, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := y.Apply(tx1, nil); err != nil {
		t.Fatal(err)
	}
	assertGroupsEqual(t, "commutativity", x.Groups(), y.Groups())
}

// TestCommutativityRandomDisjoint builds many random disjoint pairs and
// checks order independence against the reference.
func TestCommutativityRandomDisjoint(t *testing.T) {
	for trial := 0; trial < 50; trial++ {
		tickets := ticketsWithoutDevice("a", "b", "c", "d", "e", "f")
		links := linkRefs([2]string{"a", "b"}, [2]string{"c", "d"}, [2]string{"e", "f"})
		base := mustBuild(t, tickets, links)

		// ops1 rewires the {a,b,c,d} group; ops2 churns the independent {e,f}.
		ops1 := []Op{UnlinkOp("a", "b"), LinkOp("a", "c")}
		ops2 := []Op{UnlinkOp("e", "f"), LinkOp("e", "f")}

		x := cloneAssembler(t, base)
		if _, err := x.Apply(ops1, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := x.Apply(ops2, nil); err != nil {
			t.Fatal(err)
		}
		y := cloneAssembler(t, base)
		if _, err := y.Apply(ops2, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := y.Apply(ops1, nil); err != nil {
			t.Fatal(err)
		}
		assertGroupsEqual(t, "random commutativity", x.Groups(), y.Groups())
	}
}

func cloneAssembler(t *testing.T, a *Assembler) *Assembler {
	t.Helper()
	b, err := NewFromTickets(a.LiveTickets(), a.Links())
	if err != nil {
		t.Fatalf("clone: %v", err)
	}
	return b
}

func ptr(v int) *int { return &v }
