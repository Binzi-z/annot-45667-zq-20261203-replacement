# Repair-ticket linking service

Go implementation of the ticket-linking backend described in `task/PROMPT.txt`.

## Model

- A `Ticket` has an `id`, an optional `store`, and an optional `device` product tag.
- A link is an undirected edge between two tickets.
- A **verified** link is effective. A link submitted with `Verified = false` is a
  **proposal**: it is recorded (`PendingLinks`) but does not connect anything.
  A later verified link for the same pair promotes the proposal.
- A connected component may contain **at most one non-empty device tag**. A merge
  that would put two different devices in one component is a conflict.
- The **representative (root)** of a component is the lexicographically smallest
  live ticket id. It is recomputed only for components a mutation changes, so it
  never returns a stale or deleted ticket.

## Operations

`Apply(ops, base)` runs a batch atomically:

- `Link` (verified or proposal), `Unlink`, `AddTicket`, `DeleteTicket`.
- Every link is checked against the *current* components. If any op fails, the
  whole batch rolls back and the error names the first failing link
  (`ConflictError.Index`) plus the two current stable representatives
  (`RepA`, `RepB`).
- `base` is the version the caller observed. It may be older than the current
  head — cross-version submissions are validated against the live head, so a
  device conflict that only appears after an earlier merge is still caught.
  A base ahead of the head is rejected with `BaseAheadError`.
- A committed batch increments the version and stores an immutable
  `VersionView` (all groups, their reps, members, and device).

`ApplyTransactions` runs several transactions under one lock. A failed
transaction rolls back only itself; independent transactions still commit and
later ones see their effects. This is how concurrent old-version submissions are
resolved deterministically.

## Unlink / splitting

Removing an active edge triggers a local scan from both endpoints. Components
elsewhere are never visited.

- If the endpoints still connect, the graph did **not** split: grouping and
  representatives are unchanged (this is the cycle / alternative-path case).
- If they no longer connect, only that component is repartitioned into the two
  sides the scan found, and both new representatives are recomputed from actual
  live members.
- `ScanReport` records `Split`, the real `ScannedNodes` / `ScannedEdges`, and the
  two resulting reps.

Proposals are independent of the active graph: an `Unlink` of a pair that is
only a proposal simply withdraws the proposal.

## Historical views & deletion

`View(v)` returns the grouping computed when version `v` committed, with
`VersionView.Root(id)` for the root at that time. Deleting a ticket never
changes old snapshots; it removes that ticket's active and pending edges and
recomputes only the affected component. Deleted ticket ids stay deleted
(`DeletedTicketError` on re-add), so an expired representative cannot reappear.

## Reference & tests

- `reference.go` is a deliberately naive recomputation (`Reference`) sharing no
  code with `Assembler`. Tests compare every incremental result to it.
- Small-graph tests: bridge split, cycle unlink, alternative chain, conflict
  rollback, deleted node inside a batch, proposals, historical snapshots, stale
  representatives.
- Reference-comparison tests: cycle created after batch deletions, expired reps,
  two-old-version concurrent conflicts, conflict only after a merge,
  commutativity of disjoint transactions.
- `TestHundredThousandLocalUnlink` builds 100,000 synthetic tickets in 8
  components of 12,500 and reports the actual scan of one local unlink:
  12,500 nodes / 12,498 edges and exactly 2 rebuilt components; the other 6
  components are untouched. A cycle component is also checked.

## Run

```
go test ./...
go run ./cmd/feedback -sample task/sample.json
go run ./cmd/feedback -bench
```
