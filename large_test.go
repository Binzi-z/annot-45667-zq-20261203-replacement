package feedback

import (
	"fmt"
	"testing"
	"time"
)

// LargeUnlinkReport is the measured result of one local unlink on a large
// synthetic graph. It reports only work that actually happened.
type LargeUnlinkReport struct {
	TotalTickets        int     `json:"total_tickets"`
	TotalComponents     int     `json:"total_components"`
	TotalEdges          int     `json:"total_edges"`
	Edge                EdgeRef `json:"edge"`
	Split               bool    `json:"split"`
	ScannedNodes        int     `json:"scanned_nodes"`
	ScannedEdges        int     `json:"scanned_edges"`
	ScannedComponents   int     `json:"scanned_components"`
	UntouchedComponents int     `json:"untouched_components"`
	RepA                string  `json:"rep_a,omitempty"`
	RepB                string  `json:"rep_b,omitempty"`
	Duration            string  `json:"duration"`
}

// buildSynthetic creates total tickets split into components of size
// componentSize. Components alternate between chains and a cycle. Device tags
// are uniform inside a component and distinct across components, so every
// link used is legal.
func buildSynthetic(total, componentSize int) ([]Ticket, []EdgeRef) {
	var tickets []Ticket
	var links []EdgeRef
	id := func(i int) string { return fmt.Sprintf("t%06d", i) }
	for start := 0; start < total; start += componentSize {
		end := start + componentSize
		if end > total {
			end = total
		}
		device := fmt.Sprintf("model-%d", (start/componentSize)%4)
		cycle := start/componentSize == 7%((total+componentSize-1)/componentSize)
		for i := start; i < end; i++ {
			tickets = append(tickets, Ticket{ID: id(i), Store: fmt.Sprintf("store-%d", i%10), Device: device})
			if i > start {
				links = append(links, EdgeRef{A: id(i - 1), B: id(i)})
			}
		}
		if cycle && end-start > 2 {
			links = append(links, EdgeRef{A: id(start), B: id(end - 1)})
		}
	}
	return tickets, links
}

// TestHundredThousandLocalUnlink builds 100,000 synthetic tickets and reports
// the actual nodes, edges, and components scanned by a local unlink. No
// component other than the affected one is touched.
func TestHundredThousandLocalUnlink(t *testing.T) {
	const total = 100000
	const size = 12500 // 8 components
	tickets, links := buildSynthetic(total, size)

	start := time.Now()
	a, err := NewFromTickets(tickets, links)
	if err != nil {
		t.Fatalf("build 100k: %v", err)
	}
	buildDur := time.Since(start)

	if len(a.LiveTickets()) != total {
		t.Fatalf("live tickets = %d, want %d", len(a.LiveTickets()), total)
	}
	compsBefore := len(a.Groups())

	// Find the middle bridge of the first chain: t000000 ... t012499.
	const mid = size/2 - 1
	edge := EdgeRef{A: fmt.Sprintf("t%06d", mid), B: fmt.Sprintf("t%06d", mid+1)}
	before := a.Metrics()
	if _, err := a.Unlink(edge.A, edge.B); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	after := a.Metrics()
	scans := a.Scans()
	if len(scans) != 1 {
		t.Fatalf("scans = %d, want 1", len(scans))
	}
	scan := scans[0]
	if !scan.Split {
		t.Fatalf("expected a split, got %+v", scan)
	}
	// Both halves of the chain: 12,500 nodes, 12,498 surviving edges.
	if scan.ScannedNodes != size {
		t.Fatalf("scanned nodes = %d, want %d (only the affected component)", scan.ScannedNodes, size)
	}
	if scan.ScannedEdges != size-2 {
		t.Fatalf("scanned edges = %d, want %d", scan.ScannedEdges, size-2)
	}
	// Exactly two components were rebuilt (the two halves); the other 6
	// components were not touched.
	if delta := after.ComponentsRebuilt - before.ComponentsRebuilt; delta != 2 {
		t.Fatalf("components rebuilt = %d, want 2", delta)
	}
	if delta := after.ScanNodes - before.ScanNodes; delta != size {
		t.Fatalf("scan node metric = %d, want %d", delta, size)
	}

	// A cycle component: removing an edge does not split, and the scan is
	// bounded by that component.
	cycleStart := size * 7
	cycleEdge := EdgeRef{
		A: fmt.Sprintf("t%06d", cycleStart),
		B: fmt.Sprintf("t%06d", cycleStart+size-1),
	}
	beforeCycle := a.Metrics()
	if _, err := a.Unlink(cycleEdge.A, cycleEdge.B); err != nil {
		t.Fatalf("cycle unlink: %v", err)
	}
	afterCycle := a.Metrics()
	cycleScan := a.Scans()[len(a.Scans())-1]
	if cycleScan.Split {
		t.Fatalf("cycle edge should not split: %+v", cycleScan)
	}
	if cycleScan.ScannedNodes != size {
		t.Fatalf("cycle scan nodes = %d, want %d", cycleScan.ScannedNodes, size)
	}
	if delta := afterCycle.ScanNodes - beforeCycle.ScanNodes; delta != size {
		t.Fatalf("cycle scan metric = %d, want %d", delta, size)
	}

	compsAfter := len(a.Groups())
	report := LargeUnlinkReport{
		TotalTickets:        total,
		TotalComponents:     compsAfter,
		TotalEdges:          len(a.Links()),
		Edge:                edge,
		Split:               true,
		ScannedNodes:        scan.ScannedNodes,
		ScannedEdges:        scan.ScannedEdges,
		ScannedComponents:   1,
		UntouchedComponents: compsAfter - 2,
		RepA:                scan.RepA,
		RepB:                scan.RepB,
		Duration:            buildDur.String(),
	}
	if scan.SideANodes != size/2 || scan.SideBNodes != size/2 {
		t.Fatalf("split sides = %d/%d, want equal halves", scan.SideANodes, scan.SideBNodes)
	}
	if scan.ComponentsBefore != compsBefore || scan.ComponentsAfter != compsBefore+1 {
		t.Fatalf("component counts = %d->%d, want %d->%d",
			scan.ComponentsBefore, scan.ComponentsAfter, compsBefore, compsBefore+1)
	}
	t.Logf("components before=%d after=%d", compsBefore, compsAfter)
	t.Logf("report: %+v", report)
	// The build metric counters should show one rebuild per ticket construction
	// plus the split bookkeeping; the reported per-scan counters are what
	// matter for the local cost.
}
