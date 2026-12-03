package feedback

// Assembler maintains the live link graph, its connected components (the
// grouping query), and an immutable history of each committed version.
//
// Invariants:
//   - An active edge exists iff it was submitted as a verified link. Unverified
//     proposals are remembered but never connect tickets.
//   - Every component contains at most one non-empty device tag.
//   - The representative of a component is the lexicographically smallest live
//     member id. Representatives are recomputed only for the components that a
//     mutation actually changes.
//   - A version snapshot is never modified after it is stored.

import (
	"fmt"
	"sort"
	"sync"
)

type nodeState struct {
	ticket Ticket
}

type component struct {
	rep     string
	members map[string]struct{}
	devices map[string]struct{}
	stores  map[string]struct{}
}

type Assembler struct {
	mu sync.Mutex

	version   int
	nodes     map[string]*nodeState
	deleted   map[string]bool
	adjacency map[string]map[string]struct{}
	pending   map[string]map[string]struct{}

	comps    map[string]*component // keyed by representative
	nodeComp map[string]string     // id -> representative

	history map[int]VersionView
	scans   []ScanReport
	metrics Metrics
}

func NewAssembler() *Assembler {
	a := &Assembler{}
	a.init()
	return a
}

func (a *Assembler) init() {
	a.nodes = make(map[string]*nodeState)
	a.deleted = make(map[string]bool)
	a.adjacency = make(map[string]map[string]struct{})
	a.pending = make(map[string]map[string]struct{})
	a.comps = make(map[string]*component)
	a.nodeComp = make(map[string]string)
	a.history = map[int]VersionView{0: {Version: 0, Groups: []Group{}}}
}

// NewFromTickets builds an assembler from an existing graph. All tickets and
// links are committed as version 1. Links that would create a device conflict
// are rejected with a ConflictError.
func NewFromTickets(tickets []Ticket, links []EdgeRef) (*Assembler, error) {
	a := NewAssembler()
	ops := make([]Op, 0, len(tickets)+len(links))
	for _, t := range tickets {
		ops = append(ops, AddTicketOp(t))
	}
	for _, l := range links {
		ops = append(ops, LinkOp(l.A, l.B))
	}
	if _, err := a.Apply(ops, nil); err != nil {
		return nil, err
	}
	return a, nil
}

func cloneTicket(t *Ticket) Ticket {
	if t == nil {
		return Ticket{}
	}
	return *t
}

func pairKey(x, y string) string {
	if x > y {
		x, y = y, x
	}
	return x + "\x00" + y
}

// ---------------------------------------------------------------- utilities

func (a *Assembler) live(id string) bool {
	_, ok := a.nodes[id]
	return ok && !a.deleted[id]
}

func (a *Assembler) neighbours(id string) map[string]struct{} {
	m := a.adjacency[id]
	if m == nil {
		m = map[string]struct{}{}
		a.adjacency[id] = m
	}
	return m
}

func (a *Assembler) removeAdjacency(x, y string) {
	if m := a.adjacency[x]; m != nil {
		delete(m, y)
		if len(m) == 0 {
			delete(a.adjacency, x)
		}
	}
	if m := a.adjacency[y]; m != nil {
		delete(m, x)
		if len(m) == 0 {
			delete(a.adjacency, y)
		}
	}
}

func (a *Assembler) addAdjacency(x, y string) {
	a.neighbours(x)[y] = struct{}{}
	a.neighbours(y)[x] = struct{}{}
}

func (a *Assembler) hasEdge(x, y string) bool {
	m := a.adjacency[x]
	if m == nil {
		return false
	}
	_, ok := m[y]
	return ok
}

func (a *Assembler) addPending(x, y string) (addedX, addedY bool) {
	if a.pending[x] == nil {
		a.pending[x] = make(map[string]struct{})
	}
	if _, ok := a.pending[x][y]; !ok {
		a.pending[x][y] = struct{}{}
		addedX = true
	}
	if a.pending[y] == nil {
		a.pending[y] = make(map[string]struct{})
	}
	if _, ok := a.pending[y][x]; !ok {
		a.pending[y][x] = struct{}{}
		addedY = true
	}
	return addedX, addedY
}

func (a *Assembler) removePendingPair(x, y string) (removedX, removedY bool) {
	if m := a.pending[x]; m != nil {
		if _, ok := m[y]; ok {
			delete(m, y)
			removedX = true
			if len(m) == 0 {
				delete(a.pending, x)
			}
		}
	}
	if m := a.pending[y]; m != nil {
		if _, ok := m[x]; ok {
			delete(m, x)
			removedY = true
			if len(m) == 0 {
				delete(a.pending, y)
			}
		}
	}
	return
}

func (a *Assembler) currentRep(id string) string {
	if !a.live(id) {
		return ""
	}
	return a.nodeComp[id]
}

func (a *Assembler) compOf(id string) *component {
	rep := a.nodeComp[id]
	if rep == "" {
		return nil
	}
	return a.comps[rep]
}

func (a *Assembler) buildComponent(members map[string]struct{}) *component {
	c := &component{
		members: make(map[string]struct{}, len(members)),
		devices: make(map[string]struct{}),
		stores:  make(map[string]struct{}),
	}
	for id := range members {
		if a.deleted[id] {
			continue
		}
		n := a.nodes[id]
		if n == nil {
			continue
		}
		c.members[id] = struct{}{}
		if c.rep == "" || id < c.rep {
			c.rep = id
		}
		if n.ticket.Device != "" {
			c.devices[n.ticket.Device] = struct{}{}
		}
		if n.ticket.Store != "" {
			c.stores[n.ticket.Store] = struct{}{}
		}
	}
	a.metrics.ComponentsRebuilt++
	a.metrics.CacheMisses++
	return c
}

func (a *Assembler) singletonComponent(id string) *component {
	members := map[string]struct{}{id: {}}
	c := a.buildComponent(members)
	a.comps[c.rep] = c
	a.nodeComp[id] = c.rep
	return c
}

func (a *Assembler) groupsLocked() []Group {
	out := make([]Group, 0, len(a.comps))
	for _, c := range a.comps {
		members := make([]string, 0, len(c.members))
		for id := range c.members {
			if a.live(id) {
				members = append(members, id)
			}
		}
		if len(members) == 0 {
			continue
		}
		sort.Strings(members)
		device := ""
		if len(c.devices) == 1 {
			for d := range c.devices {
				device = d
			}
		}
		out = append(out, Group{Rep: c.rep, Members: members, Device: device})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rep < out[j].Rep })
	return out
}

func cloneGroups(g []Group) []Group {
	out := make([]Group, len(g))
	for i := range g {
		out[i] = Group{Rep: g[i].Rep, Device: g[i].Device, Members: append([]string(nil), g[i].Members...)}
	}
	return out
}

func (a *Assembler) viewLocked(v int) VersionView {
	return VersionView{Version: v, Groups: cloneGroups(a.groupsLocked())}
}

// --------------------------------------------------------------- public read

func (a *Assembler) Version() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.version
}

func (a *Assembler) Groups() []Group {
	a.mu.Lock()
	defer a.mu.Unlock()
	return cloneGroups(a.groupsLocked())
}

// Root returns the current stable representative of the component owning id.
// It returns "" for deleted or unknown tickets.
func (a *Assembler) Root(id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.currentRep(id)
}

// View returns the grouping computed when version v was committed.
func (a *Assembler) View(v int) (VersionView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v < 0 || v > a.version {
		return VersionView{}, &VersionError{Version: v, Current: a.version}
	}
	view, ok := a.history[v]
	if !ok {
		return VersionView{}, &VersionError{Version: v, Current: a.version}
	}
	return VersionView{Version: view.Version, Groups: cloneGroups(view.Groups)}, nil
}

func (a *Assembler) Versions() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]int, 0, len(a.history))
	for v := range a.history {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func (a *Assembler) LiveTickets() []Ticket {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Ticket
	for id, n := range a.nodes {
		if a.deleted[id] {
			continue
		}
		t := n.ticket
		t.ID = id
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Links returns the active, verified links in canonical sorted order.
func (a *Assembler) Links() []EdgeRef {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := make(map[string]struct{})
	var out []EdgeRef
	for x, m := range a.adjacency {
		for y := range m {
			k := pairKey(x, y)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			if x < y {
				out = append(out, EdgeRef{A: x, B: y})
			} else {
				out = append(out, EdgeRef{A: y, B: x})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].A != out[j].A {
			return out[i].A < out[j].A
		}
		return out[i].B < out[j].B
	})
	return out
}

// PendingLinks returns unverified proposals. They do not affect grouping.
func (a *Assembler) PendingLinks() []EdgeRef {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := make(map[string]struct{})
	var out []EdgeRef
	for x, m := range a.pending {
		for y := range m {
			k := pairKey(x, y)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			if x < y {
				out = append(out, EdgeRef{A: x, B: y})
			} else {
				out = append(out, EdgeRef{A: y, B: x})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].A != out[j].A {
			return out[i].A < out[j].A
		}
		return out[i].B < out[j].B
	})
	return out
}

// Advisory is returned by VerifySuggestion when a proposal is rejected. It
// names the two current stable representatives the operator should look at.
type Advisory struct {
	Reason string `json:"reason"`
	RepA   string `json:"rep_a"`
	RepB   string `json:"rep_b"`
}

// VerifySuggestion checks a proposal without mutating the graph. Proposal
// admission follows the same device rule that a later verified merge would.
func (a *Assembler) VerifySuggestion(x, y string) (*Advisory, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if x == "" || y == "" {
		return nil, &ConflictError{Reason: "link endpoint is empty"}
	}
	if err := a.endpointError(x); err != nil {
		if ce, ok := err.(*ConflictError); ok {
			ce.RepA = a.currentRep(x)
			ce.RepB = a.currentRep(y)
		}
		return nil, err
	}
	if err := a.endpointError(y); err != nil {
		if ce, ok := err.(*ConflictError); ok {
			ce.RepA = a.currentRep(x)
			ce.RepB = a.currentRep(y)
		}
		return nil, err
	}
	if x == y {
		return nil, nil
	}
	cx := a.compOf(x)
	cy := a.compOf(y)
	if cx == nil || cy == nil || cx == cy {
		return nil, nil
	}
	if len(cx.devices) > 0 && len(cy.devices) > 0 {
		dx, dy := "", ""
		for d := range cx.devices {
			dx = d
		}
		for d := range cy.devices {
			dy = d
		}
		if dx != dy {
			return &Advisory{Reason: fmt.Sprintf("device conflict %q vs %q", dx, dy), RepA: cx.rep, RepB: cy.rep}, nil
		}
	}
	return nil, nil
}

func (a *Assembler) Scans() []ScanReport {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]ScanReport, len(a.scans))
	copy(out, a.scans)
	return out
}

func (a *Assembler) Metrics() Metrics {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.metrics
}

func (a *Assembler) History() []VersionView {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]VersionView, 0, len(a.history))
	for v := 0; v <= a.version; v++ {
		view, ok := a.history[v]
		if !ok {
			continue
		}
		out = append(out, VersionView{Version: view.Version, Groups: cloneGroups(view.Groups)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out
}

// ------------------------------------------------------------ operation layer

type undoFn func()

// Apply executes ops atomically at the given base version. A nil base means
// "current version". A base older than the current version is accepted:
// cross-version submissions are validated against the live state, including
// device conflicts that only appear after an earlier transaction merged two
// components. A successful commit increments the version by one.
func (a *Assembler) Apply(ops []Op, base *int) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b := a.version
	if base != nil {
		b = *base
	}
	return a.applyLocked(ops, b)
}

func (a *Assembler) AddTicketAndLink(t Ticket, x, y string) (int, error) {
	return a.Apply([]Op{AddTicketOp(t), LinkOp(x, y)}, nil)
}

func (a *Assembler) ApplyHead(ops ...Op) (int, error) {
	return a.Apply(ops, nil)
}

func (a *Assembler) Link(x, y string) (int, error) {
	return a.Apply([]Op{LinkOp(x, y)}, nil)
}

func (a *Assembler) Unlink(x, y string) (int, error) {
	return a.Apply([]Op{UnlinkOp(x, y)}, nil)
}

func (a *Assembler) applyLocked(ops []Op, base int) (int, error) {
	if base > a.version {
		return a.version, &BaseAheadError{Base: base, Current: a.version}
	}
	startVersion := a.version
	startMetrics := a.metrics
	var undo []undoFn
	var scans []ScanReport

	rollback := func(opUndo []undoFn) {
		for i := len(opUndo) - 1; i >= 0; i-- {
			opUndo[i]()
		}
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		a.metrics = startMetrics
		a.metrics.Rollbacks = startMetrics.Rollbacks + 1
	}

	for idx, op := range ops {
		var err error
		var opsUndo []undoFn
		var opScans []ScanReport
		switch op.Kind {
		case OpAddTicket:
			opsUndo, err = a.doAddTicket(op)
		case OpDeleteTicket:
			opsUndo, opScans, err = a.doDeleteTicket(op)
		case OpLink:
			opsUndo, err = a.doLink(op)
		case OpUnlink:
			opsUndo, opScans, err = a.doUnlink(op)
		default:
			err = fmt.Errorf("unknown operation kind %d", op.Kind)
		}
		if err != nil {
			rollback(opsUndo)
			if ce, ok := err.(*ConflictError); ok {
				ce.Index = idx
				ce.Op = op
				ce.Base = base
				ce.Version = startVersion
			}
			return startVersion, err
		}
		undo = append(undo, opsUndo...)
		for i := range opScans {
			opScans[i].OpIndex = idx
		}
		scans = append(scans, opScans...)
	}

	a.version = startVersion + 1
	a.history[a.version] = a.viewLocked(a.version)
	for i := range scans {
		scans[i].Version = a.version
	}
	a.scans = append(a.scans, scans...)
	return a.version, nil
}

func (a *Assembler) doAddTicket(op Op) ([]undoFn, error) {
	if op.Ticket == nil {
		return nil, &ConflictError{Reason: "nil ticket"}
	}
	id := op.Ticket.ID
	if id == "" {
		return nil, &ConflictError{Reason: "ticket id is empty"}
	}
	if a.deleted[id] {
		return nil, &DeletedTicketError{ID: id}
	}
	if _, ok := a.nodes[id]; ok {
		return nil, &ConflictError{Reason: fmt.Sprintf("ticket %q already exists", id)}
	}
	t := cloneTicket(op.Ticket)
	t.ID = id
	a.nodes[id] = &nodeState{ticket: t}
	a.metrics.AddTicketOps++
	a.singletonComponent(id)
	undo := []undoFn{func() {
		delete(a.nodes, id)
		delete(a.comps, id)
		delete(a.nodeComp, id)
	}}
	return undo, nil
}

func (a *Assembler) endpointError(id string) error {
	if a.deleted[id] {
		return &ConflictError{Reason: fmt.Sprintf("ticket %q was deleted", id)}
	}
	if _, ok := a.nodes[id]; !ok {
		return &ConflictError{Reason: fmt.Sprintf("unknown ticket %q", id)}
	}
	return nil
}

func (a *Assembler) doLink(op Op) ([]undoFn, error) {
	x, y := op.A, op.B
	if x == "" || y == "" {
		return nil, &ConflictError{Reason: "link endpoint is empty"}
	}
	if x == y {
		a.metrics.LinkOps++
		return nil, nil
	}
	if err := a.endpointError(x); err != nil {
		if ce, ok := err.(*ConflictError); ok {
			ce.RepA = a.currentRep(x)
			ce.RepB = a.currentRep(y)
		}
		return nil, err
	}
	if err := a.endpointError(y); err != nil {
		if ce, ok := err.(*ConflictError); ok {
			ce.RepA = a.currentRep(x)
			ce.RepB = a.currentRep(y)
		}
		return nil, err
	}
	verified := op.linkVerified()
	a.metrics.LinkOps++

	if !verified {
		ax, ay := a.addPending(x, y)
		undo := []undoFn{func() {
			if ax {
				if m := a.pending[x]; m != nil {
					delete(m, y)
					if len(m) == 0 {
						delete(a.pending, x)
					}
				}
			}
			if ay {
				if m := a.pending[y]; m != nil {
					delete(m, x)
					if len(m) == 0 {
						delete(a.pending, y)
					}
				}
			}
		}}
		return undo, nil
	}

	var undo []undoFn

	// A verified link also satisfies a previous proposal for the same pair.
	if rx, ry := a.removePendingPair(x, y); rx || ry {
		undo = append(undo, func() {
			if rx || ry {
				a.addPending(x, y)
			}
		})
	}

	if a.hasEdge(x, y) {
		a.metrics.CacheHits++
		return undo, nil
	}

	cx := a.comps[a.nodeComp[x]]
	cy := a.comps[a.nodeComp[y]]
	if cx == nil || cy == nil {
		return undo, &ConflictError{Reason: "component cache miss", RepA: a.currentRep(x), RepB: a.currentRep(y)}
	}
	if cx == cy {
		a.addAdjacency(x, y)
		a.metrics.CacheHits++
		undo = append(undo, func() {
			a.removeAdjacency(x, y)
		})
		return undo, nil
	}

	// Device rule: a merged component may contain at most one non-empty
	// device. This is checked against the union of both live components, so a
	// conflict that only exists after a preceding merge is still caught.
	if len(cx.devices) > 0 && len(cy.devices) > 0 {
		dx, dy := "", ""
		for d := range cx.devices {
			dx = d
		}
		for d := range cy.devices {
			dy = d
		}
		if dx != dy {
			return undo, &ConflictError{
				Reason: fmt.Sprintf("device conflict merging %q and %q", dx, dy),
				RepA:   cx.rep,
				RepB:   cy.rep,
			}
		}
	}

	target, other := cx, cy
	if cy.rep < cx.rep {
		target, other = cy, cx
	}
	otherRep := other.rep
	otherMembers := make([]string, 0, len(other.members))
	for m := range other.members {
		otherMembers = append(otherMembers, m)
	}
	addedDevices := make([]string, 0, len(other.devices))
	for d := range other.devices {
		if _, ok := target.devices[d]; !ok {
			target.devices[d] = struct{}{}
			addedDevices = append(addedDevices, d)
		}
	}
	addedStores := make([]string, 0, len(other.stores))
	for s := range other.stores {
		if _, ok := target.stores[s]; !ok {
			target.stores[s] = struct{}{}
			addedStores = append(addedStores, s)
		}
	}
	for _, m := range otherMembers {
		target.members[m] = struct{}{}
		a.nodeComp[m] = target.rep
	}
	delete(a.comps, otherRep)
	a.addAdjacency(x, y)
	a.metrics.CacheHits++
	a.metrics.ComponentsRebuilt++

	undo = append(undo, func() {
		a.removeAdjacency(x, y)
		for _, m := range otherMembers {
			delete(target.members, m)
			a.nodeComp[m] = otherRep
		}
		for _, d := range addedDevices {
			delete(target.devices, d)
		}
		for _, s := range addedStores {
			delete(target.stores, s)
		}
		a.comps[otherRep] = other
	})
	return undo, nil
}

// localScan performs an exact exploration of the component(s) touched by a
// removed edge. It only ever visits nodes reachable from x or y; components
// elsewhere are never read. The returned node/edge counts are therefore the
// real cost of the unlink, not an estimate.
type scanResult struct {
	connected   bool
	scannedSide map[string]struct{} // the side reachable from x
	otherSide   map[string]struct{} // the side reachable from y when split
	scanned     int
	edges       int
}

func (a *Assembler) bfs(start string) (map[string]struct{}, int) {
	seen := map[string]struct{}{start: {}}
	queue := []string{start}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for nb := range a.adjacency[n] {
			if _, ok := seen[nb]; ok {
				continue
			}
			if a.live(nb) {
				seen[nb] = struct{}{}
				queue = append(queue, nb)
			}
		}
	}
	// Count edges whose two endpoints both lie in the visited set. Each such
	// undirected edge is seen from both ends, so halve the count.
	edges := 0
	for n := range seen {
		for nb := range a.adjacency[n] {
			if _, ok := seen[nb]; ok {
				edges++
			}
		}
	}
	return seen, edges / 2
}

func (a *Assembler) localScan(x, y string) scanResult {
	a.metrics.ComponentScans++
	seenX, edgesX := a.bfs(x)
	if _, ok := seenX[y]; ok {
		return scanResult{connected: true, scannedSide: seenX, scanned: len(seenX), edges: edgesX}
	}
	seenY, edgesY := a.bfs(y)
	return scanResult{
		connected:   false,
		scannedSide: seenX,
		otherSide:   seenY,
		scanned:     len(seenX) + len(seenY),
		edges:       edgesX + edgesY,
	}
}

func (a *Assembler) doUnlink(op Op) ([]undoFn, []ScanReport, error) {
	x, y := op.A, op.B
	if x == "" || y == "" {
		return nil, nil, &ConflictError{Reason: "unlink endpoint is empty"}
	}
	a.metrics.UnlinkOps++

	var undo []undoFn

	// Dropping a proposal is independent of the active graph.
	if rx, ry := a.removePendingPair(x, y); rx || ry {
		undo = append(undo, func() {
			if rx || ry {
				a.addPending(x, y)
			}
		})
	}

	if x == y || !a.hasEdge(x, y) {
		return undo, nil, nil
	}

	oldComp := a.compOf(x)
	compsBefore := len(a.comps)
	a.removeAdjacency(x, y)
	a.metrics.CacheHits++
	undo = append(undo, func() {
		a.addAdjacency(x, y)
	})

	scan := a.localScan(x, y)
	a.metrics.ScanNodes += scan.scanned
	a.metrics.ScanEdges += scan.edges
	report := ScanReport{
		A: x, B: y,
		Split:             !scan.connected,
		BeforeRep:         "",
		ScannedComponents: 1,
		ScannedNodes:      scan.scanned,
		ScannedEdges:      scan.edges,
		ComponentsBefore:  compsBefore,
	}
	if oldComp != nil {
		report.BeforeRep = oldComp.rep
	}
	if scan.connected || oldComp == nil {
		report.ComponentsAfter = len(a.comps)
		return undo, []ScanReport{report}, nil
	}

	// True split: only the affected component is repartitioned, and both new
	// representatives are recomputed from their actual live members. The other
	// side is known from the scan; no unrelated component is visited.
	otherMembers := scan.otherSide
	cNew := a.buildComponent(scan.scannedSide)
	cRest := a.buildComponent(otherMembers)
	oldRep := oldComp.rep
	delete(a.comps, oldRep)
	a.comps[cNew.rep] = cNew
	a.comps[cRest.rep] = cRest
	for id := range oldComp.members {
		if _, ok := scan.scannedSide[id]; ok {
			a.nodeComp[id] = cNew.rep
		} else {
			a.nodeComp[id] = cRest.rep
		}
	}
	report.RepA = cNew.rep
	report.RepB = cRest.rep
	report.SideANodes = len(scan.scannedSide)
	report.SideBNodes = len(otherMembers)
	report.ComponentsAfter = len(a.comps)

	undo = append(undo, func() {
		delete(a.comps, cNew.rep)
		delete(a.comps, cRest.rep)
		a.comps[oldRep] = oldComp
		for id := range oldComp.members {
			a.nodeComp[id] = oldRep
		}
	})
	return undo, []ScanReport{report}, nil
}

func (a *Assembler) doDeleteTicket(op Op) ([]undoFn, []ScanReport, error) {
	id := op.A
	if id == "" {
		return nil, nil, &ConflictError{Reason: "delete endpoint is empty"}
	}
	if a.deleted[id] {
		return nil, nil, nil
	}
	node, ok := a.nodes[id]
	if !ok {
		return nil, nil, nil
	}
	a.metrics.DeleteTicketOps++

	oldComp := a.compOf(id)
	neighbours := make([]string, 0, len(a.adjacency[id]))
	for nb := range a.adjacency[id] {
		neighbours = append(neighbours, nb)
	}
	var pendingUndo []undoFn
	for nb := range a.pending[id] {
		if rx, ry := a.removePendingPair(id, nb); rx || ry {
			n2 := nb
			pendingUndo = append(pendingUndo, func() {
				a.addPending(id, n2)
			})
		}
	}
	for _, nb := range neighbours {
		a.removeAdjacency(id, nb)
	}
	delete(a.adjacency, id)
	a.deleted[id] = true

	var pieces []*component
	if oldComp != nil {
		delete(a.comps, oldComp.rep)
		remaining := make(map[string]struct{}, len(oldComp.members)-1)
		for m := range oldComp.members {
			if m != id {
				remaining[m] = struct{}{}
			}
		}
		visited := make(map[string]bool)
		for m := range remaining {
			if visited[m] {
				continue
			}
			// BFS the partition using adjacency after the node was removed.
			part := make(map[string]struct{})
			queue := []string{m}
			visited[m] = true
			for len(queue) > 0 {
				n := queue[0]
				queue = queue[1:]
				part[n] = struct{}{}
				for nb := range a.adjacency[n] {
					if !visited[nb] {
						if _, ok := remaining[nb]; ok {
							visited[nb] = true
							queue = append(queue, nb)
						}
					}
				}
			}
			c := a.buildComponent(part)
			pieces = append(pieces, c)
		}
		for _, c := range pieces {
			a.comps[c.rep] = c
			for m := range c.members {
				a.nodeComp[m] = c.rep
			}
		}
	}

	undo := []undoFn{func() {
		if oldComp != nil {
			for _, c := range pieces {
				delete(a.comps, c.rep)
			}
			a.comps[oldComp.rep] = oldComp
			for m := range oldComp.members {
				a.nodeComp[m] = oldComp.rep
			}
		}
		delete(a.deleted, id)
		a.nodes[id] = node
		for _, nb := range neighbours {
			a.addAdjacency(id, nb)
		}
	}}
	undo = append(undo, pendingUndo...)
	return undo, nil, nil
}

// ------------------------------------------------------------ transactions

// Transaction is a batch of operations stamped with the version its author
// observed. Base older than the current version is a cross-version submission.
type Transaction struct {
	Ops  []Op
	Base int
}

type TransactionResult struct {
	Index   int   `json:"index"`
	Base    int   `json:"base"`
	Version int   `json:"version"`
	Err     error `json:"-"`
}

func (r TransactionResult) Error() string {
	if r.Err == nil {
		return ""
	}
	return r.Err.Error()
}

func (r TransactionResult) OK() bool { return r.Err == nil }

// ApplyTransactions runs several transactions one after another under a single
// lock. A failed transaction rolls back only its own operations; independent
// transactions still commit. This models concurrent submissions from old
// versions: each is validated against the state produced by the ones that
// committed before it.
func (a *Assembler) ApplyTransactions(txns []Transaction) []TransactionResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]TransactionResult, 0, len(txns))
	for i, tx := range txns {
		base := tx.Base
		v, err := a.applyLocked(tx.Ops, base)
		out = append(out, TransactionResult{Index: i, Base: base, Version: v, Err: err})
	}
	return out
}

// TransactionsFromRevisions converts the revision payload used by the task
// sample into transactions.
func TransactionsFromRevisions(r Revision) []Transaction {
	out := make([]Transaction, 0, len(r.Transactions))
	for _, t := range r.Transactions {
		base := t.Base
		if base == 0 {
			base = r.Base
		}
		ops := make([]Op, 0, len(t.Unlink)+len(t.Link))
		for _, e := range t.Unlink {
			ops = append(ops, UnlinkOp(e.A, e.B))
		}
		for _, e := range t.Link {
			ops = append(ops, LinkOp(e.A, e.B))
		}
		out = append(out, Transaction{Ops: ops, Base: base})
	}
	return out
}

// ------------------------------------------------------------- JSON shapes

// Revision mirrors the sample.json revision block.
type Revision struct {
	Base         int               `json:"base"`
	Transactions []RevisionTxnJSON `json:"transactions"`
}

type RevisionTxnJSON struct {
	Unlink PairList `json:"unlink"`
	Link   PairList `json:"link"`
	Base   int      `json:"base"`
}

// VersionError is returned when a requested historical version does not exist.
type VersionError struct {
	Version int
	Current int
}

func (e *VersionError) Error() string {
	return fmt.Sprintf("version %d not found (current %d)", e.Version, e.Current)
}
