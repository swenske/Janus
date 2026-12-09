package agent

import (
	"context"
	"sync"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/conversations"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
)

// Event is a piece of a run, as its author's page gets it.
type Event struct {
	Seq  int    `json:"seq"`
	Type string `json:"type"` // text, thinking, tool, entry, proposal, done, failure
	// Text: a piece of the answer or of its thinking (aliases put back),
	// a tool's name, a failure's message.
	Text  string               `json:"text,omitempty"`
	Entry *conversations.Entry `json:"entry,omitempty"`
	// Proposal: a proposal's new state.
	Proposal *proposals.Proposal `json:"proposal,omitempty"`
}

// Run is a conversation's turn being answered.
type Run struct {
	Conversation string
	Account      string

	mu     sync.Mutex
	events []Event
	wake   chan struct{}
	done   bool
	cancel context.CancelFunc
}

func newRun(conv, account string, cancel context.CancelFunc) *Run {
	return &Run{Conversation: conv, Account: account, wake: make(chan struct{}), cancel: cancel}
}

func (r *Run) publish(e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return
	}
	e.Seq = len(r.events) + 1
	r.events = append(r.events, e)
	if e.Type == "done" || e.Type == "failure" {
		r.done = true
	}
	close(r.wake)
	r.wake = make(chan struct{})
}

// Since is the events after seq, a channel closed at the next one, and
// whether the run is over.
func (r *Run) Since(seq int) ([]Event, <-chan struct{}, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if seq < 0 {
		seq = 0
	}
	var out []Event
	if seq < len(r.events) {
		out = append(out, r.events[seq:]...)
	}
	return out, r.wake, r.done
}

// Stop cancels the run.
func (r *Run) Stop() { r.cancel() }

// Done says whether the run is over.
func (r *Run) Done() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.done
}
