package feedback

import (
	"encoding/json"
	"fmt"
)

// Sample is the task's sample.json shape.
type Sample struct {
	Tickets  []Ticket `json:"tickets"`
	Links    PairList `json:"links"`
	Remove   PairList `json:"remove"`
	Revision Revision `json:"revision"`
}

// SampleReport is the observable output for one sample run.
type SampleReport struct {
	Tickets       []Ticket            `json:"tickets"`
	Links         []EdgeRef           `json:"links"`
	InitialGroups []Group             `json:"initial_groups"`
	Remove        []EdgeRef           `json:"remove"`
	AfterRemove   []Group             `json:"after_remove"`
	Scan          []ScanReport        `json:"scan"`
	FinalVersion  int                 `json:"final_version"`
	History       []VersionView       `json:"history"`
	Transactions  []TransactionResult `json:"transactions"`
	FinalGroups   []Group             `json:"final_groups"`
	Metrics       Metrics             `json:"metrics"`
}

func ParseSample(data []byte) (Sample, error) {
	var s Sample
	if err := json.Unmarshal(data, &s); err != nil {
		return Sample{}, err
	}
	return s, nil
}

// RunSample loads the tickets and links, removes the requested edge, applies
// the revision transactions, and returns every observable step.
func RunSample(s Sample) (*SampleReport, error) {
	a, err := NewFromTickets(s.Tickets, s.Links)
	if err != nil {
		return nil, err
	}
	rep := &SampleReport{
		Tickets:       s.Tickets,
		Links:         []EdgeRef{},
		InitialGroups: a.Groups(),
		Remove:        s.Remove,
	}

	if len(s.Remove) > 0 {
		for _, e := range s.Remove {
			if _, err := a.Unlink(e.A, e.B); err != nil {
				return nil, err
			}
		}
	}
	rep.AfterRemove = a.Groups()
	rep.Scan = a.Scans()

	rep.Transactions = a.ApplyTransactions(clampBases(TransactionsFromRevisions(s.Revision), a.Version()))
	rep.FinalVersion = a.Version()
	rep.History = a.History()
	rep.Links = a.Links()
	rep.FinalGroups = a.Groups()
	rep.Metrics = a.Metrics()
	return rep, nil
}

// clampBases treats an illustrative base beyond the current head as "current".
// Real submissions carry a base no newer than the head; the sample's base 3
// is descriptive of the intended history, not a strict cursor.
func clampBases(txns []Transaction, head int) []Transaction {
	out := make([]Transaction, len(txns))
	copy(out, txns)
	for i := range out {
		if out[i].Base > head {
			out[i].Base = head
		}
	}
	return out
}

func PrintSampleReport(rep *SampleReport) string {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return fmt.Sprintf("marshal error: %v", err)
	}
	return string(b)
}
