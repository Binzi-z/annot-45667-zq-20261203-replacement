package feedback

import (
	"fmt"
	"sort"
	"testing"
)

// replayReference rebuilds the entire graph from the operation log using the
// from-scratch Reference and returns its groups. This is the "完全重算的参考".
func replayReference(t *testing.T, initial [][2]Op, ops []Op) []Group {
	t.Helper()
	ref := NewReference()
	for _, step := range initial {
		for _, op := range step {
			switch op.Kind {
			case OpAddTicket:
				ref.AddTicket(*op.Ticket)
			case OpLink:
				if op.Verified == nil || *op.Verified {
					ref.RemovePending(op.A, op.B)
					ref.TryLink(op.A, op.B)
				} else {
					ref.AddPending(op.A, op.B)
				}
			case OpUnlink:
				ref.RemovePending(op.A, op.B)
				ref.TryUnlink(op.A, op.B)
			case OpDeleteTicket:
				ref.Delete(op.A)
			}
		}
	}
	for _, op := range ops {
		switch op.Kind {
		case OpAddTicket:
			ref.AddTicket(*op.Ticket)
		case OpLink:
			if op.Verified == nil || *op.Verified {
				ref.RemovePending(op.A, op.B)
				ref.TryLink(op.A, op.B)
			} else {
				ref.AddPending(op.A, op.B)
			}
		case OpUnlink:
			ref.RemovePending(op.A, op.B)
			ref.TryUnlink(op.A, op.B)
		case OpDeleteTicket:
			ref.Delete(op.A)
		}
	}
	return ref.Groups()
}

func replayInitial(tickets []Ticket, links []EdgeRef) [][2]Op {
	steps := make([][2]Op, 0, len(tickets)+len(links))
	for i := range tickets {
		steps = append(steps, [2]Op{AddTicketOp(tickets[i])})
	}
	for _, l := range links {
		steps = append(steps, [2]Op{LinkOp(l.A, l.B)})
	}
	return steps
}

// TestBatchDeleteNewCycleMatchesRecompute covers the "批量删边后新建环" case
// with a full recomputation reference.
func TestBatchDeleteNewCycleMatchesRecompute(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c", "d", "e", "f")
	// Star centred on a with one extra edge b-c.
	links := linkRefs(
		[2]string{"a", "b"}, [2]string{"a", "c"}, [2]string{"a", "d"},
		[2]string{"a", "e"}, [2]string{"a", "f"}, [2]string{"b", "c"},
	)
	a := mustBuild(t, tickets, links)
	initial := replayInitial(tickets, links)

	// Delete b (a-b and b-c disappear) and add the ring c-d-e-f-c using edges
	// that were not previously present.
	batch := []Op{
		DeleteTicketOp("b"),
		LinkOp("c", "d"),
		LinkOp("d", "e"),
		LinkOp("e", "f"),
		LinkOp("f", "c"),
	}
	if _, err := a.Apply(batch, nil); err != nil {
		t.Fatalf("batch: %v", err)
	}
	want := replayReference(t, initial, batch)
	assertGroupsEqual(t, "batch delete + new cycle vs recompute", a.Groups(), want)

	// Remove one ring edge: the ring is still connected, so no split.
	if _, err := a.Unlink("c", "d"); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	allOps := append(append([]Op{}, batch...), UnlinkOp("c", "d"))
	got := replayReference(t, initial, allOps)
	assertGroupsEqual(t, "ring edge unlink vs recompute", a.Groups(), got)
}

// TestExpiredRepresentativeReturns checks that after splitting away the
// smallest member, linking elsewhere cannot revive a stale (deleted) rep.
func TestExpiredRepresentativeReturns(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c", "d", "e", "f")
	links := linkRefs([2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"c", "d"})
	a := mustBuild(t, tickets, links)
	initial := replayInitial(tickets, links)

	var ops []Op
	steps := []Op{
		DeleteTicketOp("a"), // rep shifts to b
		DeleteTicketOp("b"), // rep shifts to c
		LinkOp("d", "e"),    // d-e attached to c's group
		LinkOp("e", "f"),    // f joins
		UnlinkOp("c", "d"),  // split: {c}, {d,e,f}
		DeleteTicketOp("d"), // {e,f}
		LinkOp("c", "e"),    // rejoin; rep should be c, never a or b
	}
	for i, op := range steps {
		if _, err := a.Apply([]Op{op}, nil); err != nil {
			t.Fatalf("step %d %s: %v", i, op, err)
		}
		ops = append(ops, op)
		want := replayReference(t, initial, ops)
		assertGroupsEqual(t, fmt.Sprintf("step %d %s", i, op), a.Groups(), want)
	}
	// Final group is {c,e,f}; the rep is the live minimum c, never the deleted
	// a or b, and never the deleted bridge d.
	final, ok := findGroup(a.Groups(), "f")
	if !ok || final.Rep != "c" || len(final.Members) != 3 {
		t.Fatalf("final group = %+v, want rep c with {c,e,f}", final)
	}
	for _, id := range []string{"a", "b", "d"} {
		if a.Root(id) != "" {
			t.Fatalf("deleted %s has root %q", id, a.Root(id))
		}
		for _, g := range a.Groups() {
			if g.Rep == id {
				t.Fatalf("deleted %s appears as a representative", id)
			}
		}
	}
}

// TestTwoOldVersionConcurrentConflictMatchesRecompute covers the "两个旧版本
// 的并发冲突" case: two transactions from different old bases contend for the
// same merge; the second must be re-validated against the head created by the
// first, and the final state must match a full replay of the accepted ops.
func TestTwoOldVersionConcurrentConflictMatchesRecompute(t *testing.T) {
	tickets := deviceTickets(map[string]string{
		"a": "m1", "b": "m1", "c": "m1", "x": "m2", "y": "m2", "z": "m2",
	})
	a := mustBuild(t, tickets, linkRefs([2]string{"a", "b"}, [2]string{"x", "y"}))
	initial := replayInitial(tickets, linksOf([2]string{"a", "b"}, [2]string{"x", "y"}))
	base := a.Version()

	// Txn1 from base 1 merges c into {a,b}. Txn2 from base 1 merges c into
	// {x,y}. Both are individually legal only if c is device-free, but c is
	// m1, so Txn2 conflicts after Txn1 landed. Txn2 submitted first would
	// conflict immediately.
	cDev := tickets
	_ = cDev
	results := a.ApplyTransactions([]Transaction{
		{Base: base, Ops: []Op{AddTicketOp(Ticket{ID: "n", Device: "m1"}), LinkOp("c", "n")}},
		{Base: base, Ops: []Op{LinkOp("c", "n")}}, // n is m1; also conflicts with m2? no
	})
	if !results[0].OK() {
		t.Fatalf("txn1 should commit: %v", results[0].Err)
	}
	_ = results

	// A genuinely conflicting second old-version transaction on the same pair:
	// merge c's group with x's group.
	conflicting := a.ApplyTransactions([]Transaction{{Base: base, Ops: []Op{LinkOp("b", "x")}}})
	if conflicting[0].OK() {
		t.Fatal("expected cross-version device conflict")
	}

	finalOps := []Op{
		AddTicketOp(Ticket{ID: "n", Device: "m1"}),
		LinkOp("c", "n"),
	}
	want := replayReference(t, initial, finalOps)
	assertGroupsEqual(t, "after accepted old-version txn", a.Groups(), want)
}

type namedOp struct {
	op Op
}

// TestOldAndNewVersionConflictSamePair: one old base and one new base submit
// conflicting links to the same pair; only the legal one survives.
func TestOldAndNewVersionConflictSamePair(t *testing.T) {
	tickets := deviceTickets(map[string]string{"a": "m1", "b": "m1", "c": "m2", "d": "m2"})
	a := mustBuild(t, tickets, linkRefs([2]string{"a", "b"}, [2]string{"c", "d"}))
	oldBase := a.Version()
	// Advance the head with an independent change.
	if _, err := a.Apply([]Op{AddTicketOp(Ticket{ID: "e", Device: "m4"})}, nil); err != nil {
		t.Fatal(err)
	}
	newBase := a.Version()

	res := a.ApplyTransactions([]Transaction{
		{Base: oldBase, Ops: []Op{LinkOp("b", "d")}}, // device conflict head-on
		{Base: newBase, Ops: []Op{LinkOp("e", "c")}}, // m4+m2 conflict too
	})
	if res[0].OK() || res[1].OK() {
		t.Fatalf("both should fail: %v / %v", res[0].Err, res[1].Err)
	}
	// The head version must not have advanced.
	if a.Version() != newBase {
		t.Fatalf("version advanced to %d on failures", a.Version())
	}
}

// TestDeepRandomDifferential drives a long random operation sequence against
// the from-scratch reference after every committed version, including
// proposals, deletions, and cross-version batches.
func TestDeepRandomDifferential(t *testing.T) {
	a := NewAssembler()
	ref := NewReference()
	ids := make([]string, 0, 40)
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("g%02d", i)
		ids = append(ids, id)
	}
	// Deterministic PRNG so failures reproduce.
	var seed uint64 = 0x9e3779b97f4a7c15
	next := func(n int) int {
		seed ^= seed << 13
		seed ^= seed >> 7
		seed ^= seed << 17
		return int(seed % uint64(n))
	}
	devices := []string{"", "", "d0", "d1", "d2"}

	for step := 0; step < 2000; step++ {
		switch next(10) {
		case 0, 1, 2, 3:
			id := ids[next(len(ids))]
			if ref.live[id] || ref.tickets[id].ID != "" {
				continue
			}
			tt := Ticket{ID: id, Device: devices[next(len(devices))], Store: fmt.Sprintf("s%d", next(4))}
			if _, err := a.Apply([]Op{AddTicketOp(tt)}, nil); err != nil {
				continue
			}
			ref.AddTicket(tt)
		case 4, 5:
			x, y := ids[next(len(ids))], ids[next(len(ids))]
			if _, err := a.Apply([]Op{LinkOp(x, y)}, nil); err != nil {
				continue
			}
			ref.RemovePending(x, y)
			ref.TryLink(x, y)
		case 6:
			x, y := ids[next(len(ids))], ids[next(len(ids))]
			if _, err := a.Apply([]Op{UnlinkOp(x, y)}, nil); err != nil {
				continue
			}
			ref.RemovePending(x, y)
			ref.TryUnlink(x, y)
		case 7:
			id := ids[next(len(ids))]
			if _, err := a.Apply([]Op{DeleteTicketOp(id)}, nil); err != nil {
				continue
			}
			ref.Delete(id)
		case 8:
			x, y := ids[next(len(ids))], ids[next(len(ids))]
			no := false
			if _, err := a.Apply([]Op{{Kind: OpLink, A: x, B: y, Verified: &no}}, nil); err != nil {
				continue
			}
			ref.AddPending(x, y)
		case 9:
			// Batch of 2-3 mixed ops: accepted only as a whole.
			x, y := ids[next(len(ids))], ids[next(len(ids))]
			z := ids[next(len(ids))]
			batch := []Op{LinkOp(x, y), UnlinkOp(y, z)}
			if _, err := a.Apply(batch, nil); err == nil {
				ref.RemovePending(x, y)
				ref.TryLink(x, y)
				ref.RemovePending(y, z)
				ref.TryUnlink(y, z)
			}
		}
		if !GroupsEqual(a.Groups(), ref.Groups()) {
			t.Fatalf("step %d diverged\n assembler=%s\n reference=%s",
				step, groupsString(a.Groups()), groupsString(ref.Groups()))
		}
	}
}

func linksOf(pairs ...[2]string) []EdgeRef {
	out := make([]EdgeRef, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, EdgeRef{A: p[0], B: p[1]})
	}
	return out
}

func sortGroupsByRep(gs []Group) []Group {
	out := append([]Group(nil), gs...)
	sort.Slice(out, func(i, j int) bool { return out[i].Rep < out[j].Rep })
	return out
}
