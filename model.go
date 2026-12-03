package feedback

import (
	"encoding/json"
	"fmt"
)

// Ticket is one synthetic work order. Store and Device are the tags used by
// the linking rules: a component may only contain one non-empty device.
type Ticket struct {
	ID     string `json:"id"`
	Store  string `json:"store,omitempty"`
	Device string `json:"device,omitempty"`
}

// EdgeRef is an undirected link between two tickets. The JSON form accepts
// both ["a","b"] and {"a":"a","b":"b"}.
type EdgeRef struct {
	A string
	B string
}

func (e *EdgeRef) UnmarshalJSON(data []byte) error {
	var arr []string
	if err := json.Unmarshal(data, &arr); err == nil {
		if len(arr) != 2 {
			return fmt.Errorf("edge must have exactly two endpoints, got %d", len(arr))
		}
		e.A, e.B = arr[0], arr[1]
		return nil
	}
	var obj struct {
		A     string `json:"a"`
		B     string `json:"b"`
		From  string `json:"from"`
		To    string `json:"to"`
		Left  string `json:"left"`
		Right string `json:"right"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return fmt.Errorf("invalid edge %s", string(data))
	}
	switch {
	case obj.A != "" && obj.B != "":
		e.A, e.B = obj.A, obj.B
	case obj.From != "" && obj.To != "":
		e.A, e.B = obj.From, obj.To
	case obj.Left != "" && obj.Right != "":
		e.A, e.B = obj.Left, obj.Right
	default:
		return fmt.Errorf("edge %s needs two endpoints", string(data))
	}
	return nil
}

func (e EdgeRef) MarshalJSON() ([]byte, error) {
	return json.Marshal([2]string{e.A, e.B})
}

// PairList accepts either one pair (["a","b"]) or a list of pairs.
type PairList []EdgeRef

func (p *PairList) UnmarshalJSON(data []byte) error {
	var many []EdgeRef
	if err := json.Unmarshal(data, &many); err == nil {
		*p = many
		return nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	// Could be a single pair of strings.
	var arr []string
	if err := json.Unmarshal(data, &arr); err == nil && len(arr) == 2 {
		*p = []EdgeRef{{A: arr[0], B: arr[1]}}
		return nil
	}
	return fmt.Errorf("invalid pair list")
}

type OpKind uint8

const (
	OpLink OpKind = iota
	OpUnlink
	OpDeleteTicket
	OpAddTicket
)

// Op is one atomic operation in a batch. Verified is nil for links created by
// the convenience constructors; it defaults to true. Setting it to false
// models a link proposal that has not been confirmed by both systems.
type Op struct {
	Kind     OpKind
	A        string
	B        string
	Ticket   *Ticket
	Verified *bool
}

func LinkOp(a, b string) Op       { return Op{Kind: OpLink, A: a, B: b} }
func UnlinkOp(a, b string) Op     { return Op{Kind: OpUnlink, A: a, B: b} }
func DeleteTicketOp(id string) Op { return Op{Kind: OpDeleteTicket, A: id} }
func AddTicketOp(t Ticket) Op     { return Op{Kind: OpAddTicket, Ticket: &t} }

func (o Op) linkVerified() bool {
	return o.Verified == nil || *o.Verified
}

func (o Op) String() string {
	switch o.Kind {
	case OpLink:
		return fmt.Sprintf("link(%s,%s)", o.A, o.B)
	case OpUnlink:
		return fmt.Sprintf("unlink(%s,%s)", o.A, o.B)
	case OpDeleteTicket:
		return fmt.Sprintf("delete(%s)", o.A)
	case OpAddTicket:
		if o.Ticket != nil {
			return fmt.Sprintf("ticket(%s)", o.Ticket.ID)
		}
		return "ticket(<nil>)"
	default:
		return "op(?)"
	}
}

// ConflictError reports the first link in a batch that cannot be applied. The
// state is rolled back; RepA and RepB are the stable representatives of the
// two components as they existed just before that link.
type ConflictError struct {
	Index   int
	Op      Op
	RepA    string
	RepB    string
	Reason  string
	Base    int
	Version int
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("conflict at op %d (%s) on version %d (base %d): %s; representatives %q and %q",
		e.Index, e.Op, e.Version, e.Base, e.Reason, e.RepA, e.RepB)
}

type BaseAheadError struct {
	Base    int
	Current int
}

func (e *BaseAheadError) Error() string {
	return fmt.Sprintf("transaction base %d is ahead of current version %d", e.Base, e.Current)
}

type DeletedTicketError struct {
	ID string
}

func (e *DeletedTicketError) Error() string {
	return fmt.Sprintf("ticket %q was deleted and cannot be re-added", e.ID)
}

// Group is one connected component. Rep is the stable representative (the
// lexicographically smallest live ticket id). Device is the component's single
// non-empty device tag, or "".
type Group struct {
	Rep     string   `json:"rep"`
	Members []string `json:"members"`
	Device  string   `json:"device,omitempty"`
}

// VersionView is the immutable grouping computed for one version.
type VersionView struct {
	Version int     `json:"version"`
	Groups  []Group `json:"groups"`
}

// Root returns the representative for id at this historical version, or "".
func (v VersionView) Root(id string) string {
	for _, g := range v.Groups {
		for _, m := range g.Members {
			if m == id {
				return g.Rep
			}
		}
	}
	return ""
}

// ScanReport describes the work performed by one unlink operation. The
// counters are the actual number of nodes, adjacency entries, and connected
// components visited; no unrelated component is scanned. BeforeRep is the
// affected component's root before the removal. When Split is true,
// SideANodes/SideBNodes give the size of the two resulting groups and
// RepA/RepB their new roots.
type ScanReport struct {
	Version           int    `json:"version"`
	OpIndex           int    `json:"op_index"`
	A                 string `json:"a"`
	B                 string `json:"b"`
	Split             bool   `json:"split"`
	BeforeRep         string `json:"before_rep,omitempty"`
	ScannedComponents int    `json:"scanned_components"`
	ScannedNodes      int    `json:"scanned_nodes"`
	ScannedEdges      int    `json:"scanned_edges"`
	ComponentsBefore  int    `json:"components_before"`
	ComponentsAfter   int    `json:"components_after"`
	SideANodes        int    `json:"side_a_nodes,omitempty"`
	SideBNodes        int    `json:"side_b_nodes,omitempty"`
	RepA              string `json:"rep_a,omitempty"`
	RepB              string `json:"rep_b,omitempty"`
}

// Metrics exposes the observed cost of the component cache and local scans.
type Metrics struct {
	LinkOps           int `json:"link_ops"`
	UnlinkOps         int `json:"unlink_ops"`
	DeleteTicketOps   int `json:"delete_ticket_ops"`
	AddTicketOps      int `json:"add_ticket_ops"`
	ScanNodes         int `json:"scan_nodes"`
	ScanEdges         int `json:"scan_edges"`
	ComponentScans    int `json:"component_scans"`
	ComponentsRebuilt int `json:"components_rebuilt"`
	CacheHits         int `json:"cache_hits"`
	CacheMisses       int `json:"cache_misses"`
	Rollbacks         int `json:"rollbacks"`
}
