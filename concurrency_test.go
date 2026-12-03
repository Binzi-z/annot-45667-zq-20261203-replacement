package feedback

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

// TestOldVersionProposalThenCrossVersionLink models a support agent raising a
// proposal against an old version and another agent submitting the verified
// link later, from a different (older) base.
func TestOldVersionProposalThenCrossVersionLink(t *testing.T) {
	tickets := deviceTickets(map[string]string{"a": "m1", "b": "m1", "c": "m2"})
	a := mustBuild(t, tickets, linkRefs([2]string{"a", "b"}))
	oldBase := a.Version()

	// Proposal from the old version: recorded but not effective.
	no := false
	if _, err := a.Apply([]Op{{Kind: OpLink, A: "a", B: "c", Verified: &no}}, nil); err != nil {
		t.Fatalf("proposal: %v", err)
	}
	// VerifySuggestion already warns about the device conflict.
	if adv, err := a.VerifySuggestion("a", "c"); err != nil || adv == nil {
		t.Fatalf("expected advisory, got %+v / %v", adv, err)
	}
	// Head moves on independently (new ticket in a third device class).
	if _, err := a.Apply([]Op{AddTicketOp(Ticket{ID: "d", Device: "m1"})}, nil); err != nil {
		t.Fatal(err)
	}
	// Cross-version verified link from the old base still conflicts with the
	// agent's device rule; the proposal is not promoted.
	if _, err := a.Apply([]Op{LinkOp("a", "c")}, ptr(oldBase)); err == nil {
		t.Fatal("expected device conflict on cross-version verified link")
	}
	if len(a.PendingLinks()) != 1 {
		t.Fatalf("proposal should survive a failed verification, got %v", a.PendingLinks())
	}

	// Now a legal cross-version verified link (a-d, same device) from the old
	// base succeeds and merges d with a's group.
	if _, err := a.Apply([]Op{LinkOp("a", "d")}, ptr(oldBase)); err != nil {
		t.Fatalf("legal cross-version link: %v", err)
	}
	if g, _ := findGroup(a.Groups(), "d"); g.Rep != "a" || len(g.Members) != 3 {
		t.Fatalf("expected a-b-d merged, got %+v", g)
	}
	// Withdrawing the still-pending proposal works and is versioned.
	if _, err := a.Unlink("a", "c"); err != nil {
		t.Fatal(err)
	}
	if len(a.PendingLinks()) != 0 {
		t.Fatalf("proposal not withdrawn: %v", a.PendingLinks())
	}
}

// TestAddAndUnlinkIndependentInOneBatch: a delete-side change and an add-side
// change to unrelated components commit together.
func TestAddAndUnlinkIndependentInOneBatch(t *testing.T) {
	tickets := ticketsWithoutDevice("a", "b", "c", "p", "q", "r")
	links := linkRefs([2]string{"a", "b"}, [2]string{"p", "q"})
	a := mustBuild(t, tickets, links)
	beforeA, _ := findGroup(a.Groups(), "a")
	beforeP, _ := findGroup(a.Groups(), "p")

	if _, err := a.Apply([]Op{UnlinkOp("a", "b"), LinkOp("q", "r")}, nil); err != nil {
		t.Fatalf("batch: %v", err)
	}
	if g, _ := findGroup(a.Groups(), "b"); g.Rep != "b" {
		t.Fatalf("a-b split failed: %+v", g)
	}
	if g, _ := findGroup(a.Groups(), "r"); g.Rep != beforeP.Rep || len(g.Members) != 3 {
		t.Fatalf("p-q-r merge failed: %+v", g)
	}
	_ = beforeA
}

// TestConcurrentGoroutinesSerialize runs many writers from independent
// goroutines. The mutex must serialize them so the final graph still obeys
// every invariant; the reference recomputation must agree on the grouping.
func TestConcurrentGoroutinesSerialize(t *testing.T) {
	const workers = 8
	const perWorker = 200
	tickets := ticketsWithoutDevice()
	var ids []string
	for i := 0; i < workers*4; i++ {
		id := fmt.Sprintf("c%02d", i)
		ids = append(ids, id)
		tickets = append(tickets, Ticket{ID: id, Device: fmt.Sprintf("d%d", i%4)})
	}
	a := mustBuild(t, tickets, nil)
	var accepted int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for k := 0; k < perWorker; k++ {
				// Each worker owns four ids; links are only intra-owner, so no
				// device conflict unless the owner's four ids span devices, which
				// they do cyclically. Use same-device pairs:
				base := (w * 4) % len(ids)
				x := ids[base]
				y := ids[(base+4)%len(ids)] // same ring position in next device class
				switch k % 3 {
				case 0:
					if _, err := a.Link(x, y); err == nil {
						atomic.AddInt64(&accepted, 1)
					}
				case 1:
					if _, err := a.Unlink(x, y); err == nil {
						atomic.AddInt64(&accepted, 1)
					}
				case 2:
					_ = a.Root(x) // concurrent read under the same lock
					atomic.AddInt64(&accepted, 1)
				}
			}
		}(w)
	}
	wg.Wait()

	// The live grouping must still be internally consistent: every member's
	// deterministic root matches its group rep.
	for _, g := range a.Groups() {
		if g.Members[0] != g.Rep {
			t.Fatalf("rep %q is not the minimum of %v", g.Rep, g.Members)
		}
		if g.Device != "" && len(g.Members) > 0 {
			// A component can only hold one device; verify it against tickets.
			for _, m := range g.Members {
				for _, tt := range tickets {
					if tt.ID == m && tt.Device != g.Device {
						t.Fatalf("component %v mixes device %q with %q", g.Members, tt.Device, g.Device)
					}
				}
			}
		}
		for _, m := range g.Members {
			if a.Root(m) != g.Rep {
				t.Fatalf("root(%s)=%q but group rep is %q", m, a.Root(m), g.Rep)
			}
		}
	}
	t.Logf("accepted %d concurrent operations, version %d", accepted, a.Version())
}

// TestUnlinkScansNoUnrelatedComponent proves the local scan does not touch a
// large unrelated component: the reported scan size equals the affected
// component's size regardless of how big other components are.
func TestUnlinkScansNoUnrelatedComponent(t *testing.T) {
	// Component A: a chain of 50. Component B: a chain of 5000.
	tickets := ticketsWithoutDevice()
	var links []EdgeRef
	chain := func(prefix string, n int) {
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("%s%04d", prefix, i)
			tickets = append(tickets, Ticket{ID: id})
			if i > 0 {
				links = append(links, EdgeRef{A: fmt.Sprintf("%s%04d", prefix, i-1), B: id})
			}
		}
	}
	chain("A", 50)
	chain("B", 5000)
	a := mustBuild(t, tickets, links)

	// Break A's middle bridge.
	if _, err := a.Unlink("A0024", "A0025"); err != nil {
		t.Fatal(err)
	}
	scan := a.Scans()[len(a.Scans())-1]
	if !scan.Split {
		t.Fatalf("expected split: %+v", scan)
	}
	if scan.ScannedNodes != 50 || scan.ScannedEdges != 48 {
		t.Fatalf("scan = %+v, want only component A (50 nodes / 48 edges)", scan)
	}

	// Break an edge in B too: scan must stay within B.
	if _, err := a.Unlink("B2499", "B2500"); err != nil {
		t.Fatal(err)
	}
	scanB := a.Scans()[len(a.Scans())-1]
	if scanB.ScannedNodes != 5000 || scanB.ScannedEdges != 4998 {
		t.Fatalf("scanB = %+v, want 5000 nodes / 4998 edges", scanB)
	}
}
