package feedback

import "sort"

// Reference is an intentionally simple, from-scratch recomputation of the
// grouping. It shares no code with Assembler. Every test compares Assembler
// against it, which makes the incremental component cache and local unlink
// scans verifiable rather than self-referential.

type Reference struct {
	tickets  map[string]Ticket
	live     map[string]bool
	links    map[string]bool // pairKey -> active verified edge
	pending  map[string]bool
	deviceOK bool // whether links were built through NewReference (device rule on)
}

func NewReference() *Reference {
	return &Reference{
		tickets:  map[string]Ticket{},
		live:     map[string]bool{},
		links:    map[string]bool{},
		pending:  map[string]bool{},
		deviceOK: true,
	}
}

func (r *Reference) AddTicket(t Ticket) {
	if t.ID == "" {
		return
	}
	r.tickets[t.ID] = t
	r.live[t.ID] = true
}

func (r *Reference) hasDeviceConflict(members []string) (string, string, bool) {
	device := ""
	found := ""
	for _, id := range members {
		t := r.tickets[id]
		if t.Device == "" {
			continue
		}
		if device == "" {
			device = t.Device
			found = id
			continue
		}
		if t.Device != device {
			return found, id, true
		}
	}
	return "", "", false
}

// TryLink applies a verified edge if both endpoints are live and the resulting
// component satisfies the one-device rule.
func (r *Reference) TryLink(x, y string) bool {
	if x == y {
		return r.live[x]
	}
	if !r.live[x] || !r.live[y] {
		return false
	}
	if r.links[pairKey(x, y)] {
		return true
	}
	// Temporarily add and check the merged component.
	r.links[pairKey(x, y)] = true
	comp := r.componentOf(x)
	if _, _, bad := r.hasDeviceConflict(comp); bad {
		delete(r.links, pairKey(x, y))
		return false
	}
	return true
}

// TryUnlink removes an active edge if present. It always succeeds; a missing
// edge is a no-op.
func (r *Reference) TryUnlink(x, y string) {
	delete(r.links, pairKey(x, y))
}

func (r *Reference) AddPending(x, y string) {
	if x == y || !r.live[x] || !r.live[y] {
		return
	}
	r.pending[pairKey(x, y)] = true
}

func (r *Reference) RemovePending(x, y string) {
	delete(r.pending, pairKey(x, y))
}

func (r *Reference) Delete(id string) {
	if !r.live[id] {
		return
	}
	r.live[id] = false
	for k := range r.links {
		if edgeTouches(k, id) {
			delete(r.links, k)
		}
	}
	for k := range r.pending {
		if edgeTouches(k, id) {
			delete(r.pending, k)
		}
	}
}

func edgeTouches(key, id string) bool {
	parts := splitPairKey(key)
	return parts[0] == id || parts[1] == id
}

func splitPairKey(key string) [2]string {
	for i := 0; i < len(key); i++ {
		if key[i] == 0 {
			return [2]string{key[:i], key[i+1:]}
		}
	}
	return [2]string{key, ""}
}

func (r *Reference) neighbours(id string) []string {
	var out []string
	for k := range r.links {
		p := splitPairKey(k)
		if p[0] == id {
			out = append(out, p[1])
		} else if p[1] == id {
			out = append(out, p[0])
		}
	}
	return out
}

func (r *Reference) componentOf(start string) []string {
	if !r.live[start] {
		return nil
	}
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, nb := range r.neighbours(n) {
			if r.live[nb] && !seen[nb] {
				seen[nb] = true
				queue = append(queue, nb)
			}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Groups recomputes the entire grouping from scratch, ignoring the cache.
func (r *Reference) Groups() []Group {
	seen := map[string]bool{}
	var groups []Group
	for id := range r.live {
		if !r.live[id] || seen[id] {
			continue
		}
		members := r.componentOf(id)
		for _, m := range members {
			seen[m] = true
		}
		if len(members) == 0 {
			continue
		}
		device := ""
		for _, m := range members {
			if t := r.tickets[m]; t.Device != "" {
				if device == "" {
					device = t.Device
				}
			}
		}
		groups = append(groups, Group{Rep: members[0], Members: members, Device: device})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Rep < groups[j].Rep })
	return groups
}

func (r *Reference) Root(id string) string {
	if !r.live[id] {
		return ""
	}
	members := r.componentOf(id)
	if len(members) == 0 {
		return ""
	}
	return members[0]
}

func (r *Reference) LiveIDs() []string {
	var out []string
	for id, ok := range r.live {
		if ok {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (r *Reference) Links() []EdgeRef {
	var out []EdgeRef
	for k := range r.links {
		p := splitPairKey(k)
		out = append(out, EdgeRef{A: p[0], B: p[1]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].A != out[j].A {
			return out[i].A < out[j].A
		}
		return out[i].B < out[j].B
	})
	return out
}

func (r *Reference) Pending() []EdgeRef {
	var out []EdgeRef
	for k := range r.pending {
		p := splitPairKey(k)
		out = append(out, EdgeRef{A: p[0], B: p[1]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].A != out[j].A {
			return out[i].A < out[j].A
		}
		return out[i].B < out[j].B
	})
	return out
}

// GroupsEqual compares two groupings structurally.
func GroupsEqual(a, b []Group) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Rep != b[i].Rep || a[i].Device != b[i].Device {
			return false
		}
		if len(a[i].Members) != len(b[i].Members) {
			return false
		}
		for j := range a[i].Members {
			if a[i].Members[j] != b[i].Members[j] {
				return false
			}
		}
	}
	return true
}
