// Command feedback runs the sample flow or the synthetic 100k benchmark.
//
//	go run ./cmd/feedback -sample task/sample.json
//	go run ./cmd/feedback -bench
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"example.com/feedback/task-45667"
)

func main() {
	sample := flag.String("sample", "", "path to a sample.json payload")
	bench := flag.Bool("bench", false, "run the 100k-ticket local-unlink report")
	total := flag.Int("n", 100000, "ticket count for -bench")
	flag.Parse()

	if *sample != "" {
		data, err := os.ReadFile(*sample)
		if err != nil {
			fail(err)
		}
		s, err := feedback.ParseSample(data)
		if err != nil {
			fail(err)
		}
		rep, err := feedback.RunSample(s)
		if err != nil {
			fail(err)
		}
		fmt.Println(feedback.PrintSampleReport(rep))
		return
	}
	if *bench {
		runBench(*total)
		return
	}
	flag.Usage()
}

func runBench(total int) {
	const compSize = 12500
	tickets := make([]feedback.Ticket, 0, total)
	var links []feedback.EdgeRef
	id := func(i int) string { return fmt.Sprintf("t%06d", i) }
	for start := 0; start < total; start += compSize {
		end := start + compSize
		if end > total {
			end = total
		}
		dev := fmt.Sprintf("model-%d", (start/compSize)%4)
		for i := start; i < end; i++ {
			tickets = append(tickets, feedback.Ticket{ID: id(i), Store: fmt.Sprintf("s%d", i%10), Device: dev})
			if i > start {
				links = append(links, feedback.EdgeRef{A: id(i - 1), B: id(i)})
			}
		}
	}
	start := time.Now()
	a, err := feedback.NewFromTickets(tickets, links)
	if err != nil {
		fail(err)
	}
	build := time.Since(start)

	mid := compSize/2 - 1
	edge := feedback.EdgeRef{A: id(mid), B: id(mid + 1)}
	before := a.Metrics()
	t0 := time.Now()
	v, err := a.Unlink(edge.A, edge.B)
	if err != nil {
		fail(err)
	}
	unlink := time.Since(t0)
	after := a.Metrics()
	scan := a.Scans()[len(a.Scans())-1]

	fmt.Printf("built %d tickets / %d edges in %s (version %d)\n",
		len(tickets), len(links), build, v)
	fmt.Printf("local unlink %v took %s\n", edge, unlink)
	fmt.Printf("  split=%v scanned_nodes=%d scanned_edges=%d\n",
		scan.Split, scan.ScannedNodes, scan.ScannedEdges)
	fmt.Printf("  components_rebuilt=%d scan_nodes_total=%d\n",
		after.ComponentsRebuilt-before.ComponentsRebuilt,
		after.ScanNodes-before.ScanNodes)
	fmt.Printf("  untouched components: %d of %d\n", len(a.Groups())-2, len(a.Groups()))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
