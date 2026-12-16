package orcafleet

import (
	"errors"
	"github.com/google/uuid"
	"path/filepath"
	"time"
)

// ProposalLease binds a data-only coding thread to an existing native
// Dispatch. It neither publishes a candidate nor starts another Worker.
type ProposalLease struct {
	Ticket  Ticket
	Receipt Receipt
	q       *Queue
	dir     string
}

var errThread = errors.New("no active managed Orca dispatch")

func (q *Queue) Proposal(attempt string) (ProposalLease, error) {
	var p ProposalLease
	id, e := uuid.Parse(attempt)
	if e != nil || id == uuid.Nil || id.String() != attempt || q.fleet != nil {
		return p, errThread
	}
	p.dir = filepath.Join(q.root, attempt)
	p.q = q
	p.Ticket, e = loadTicket(p.dir)
	if e != nil || p.Ticket.Agent != "codex" || p.Ticket.RouteSHA != q.route.hash() {
		return p, errThread
	}
	p.Receipt, e = loadReceipt(p.dir, p.Ticket)
	if e != nil || p.Receipt.Run != q.route.Run {
		return p, errThread
	}
	return p, p.Live()
}
func (p ProposalLease) Live() error {
	if p.q == nil || !p.q.enabled() || !p.q.assigned(p.Ticket) || exists(p.dir, "settled.json") || exists(p.dir, resultFile) || exists(p.dir, "worker-failed.json") || requireActiveTicket(p.dir, p.Ticket, time.Now()) != nil {
		return errThread
	}
	return nil
}
func (p ProposalLease) Bind(thread, turn string) error {
	if p.Live() != nil || !opaqueID.MatchString(thread) || turn != "" && !opaqueID.MatchString(turn) {
		return errThread
	}
	name := "proposal-thread.json"
	if turn != "" {
		name = "proposal-turn.json"
	}
	return publish(p.dir, name, map[string]string{"attempt": p.Ticket.AttemptID, "run": p.Receipt.Run, "dispatch": p.Receipt.Dispatch, "thread": thread, "turn": turn})
}
