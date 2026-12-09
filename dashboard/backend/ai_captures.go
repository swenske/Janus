package main

import (
	"errors"
	"net/http"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/captures"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
)

// handleAICapture downloads a packet capture the assistant ran (an
// approved propose_capture): its author's only, and only while that
// account may still capture on the node. Audited (auditedRead): the
// traffic leaves the Controller.
func (a *app) handleAICapture(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	c, pcap, err := a.ai.captures.Get(p.User, r.PathValue("id"))
	if errors.Is(err, captures.ErrNone) {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	n, ok := a.store.Get(c.Node)
	if !ok {
		writeError(w, http.StatusNotFound, "the capture's node is no longer in the fleet")
		return
	}
	u, err := a.nodeUserFor(p, n, false)
	if err != nil || !u.Allows(pb.SystemService_PacketCapture_FullMethodName) {
		writeError(w, http.StatusForbidden, p.User+" may no longer capture packets on "+n.Name)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/vnd.tcpdump.pcap")
	h.Set("Content-Disposition", `attachment; filename="`+c.FileName()+`"`)
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(pcap)
}
