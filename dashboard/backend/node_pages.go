package main

import (
	"errors"
	"net/http"
	"strings"

	"github.com/swenske/Janus/dashboard/backend/internal/auth"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// handleNodePage serves /nodes/<id>/...: a node's page and its API
// (internal/nodeproxy), on the Controller's own origin, behind its
// accounts. The page itself (not /api/) is the node app's static files,
// public like the main page's; its API needs a permission on the node -
// the account's role, or a grant whose labels the node has - an
// operator's for a change, and is relayed for the account, each call
// with the permission that allows it - the node checks its role and
// domains itself (os:reader, os:operator, os:admin). A node that
// doesn't trust the fleet yet is reached with its service credential, an
// admin's: only an admin may use its page until it's updated.
func (a *app) handleNodePage(w http.ResponseWriter, r *http.Request) {
	id, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/nodes/"), "/")
	if !ok {
		http.Redirect(w, r, "/nodes/"+id+"/", http.StatusMovedPermanently)
		return
	}
	n, found := a.store.Get(id)
	if !found {
		http.NotFound(w, r)
		return
	}
	h, err := a.nodePage(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	page := http.StripPrefix("/nodes/"+id, h)
	if !strings.HasPrefix(rest, "api/") {
		page.ServeHTTP(w, r)
		return
	}
	a.gate(anyone, anyone, func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalOf(r)
		u, err := a.nodeUserFor(p, n, !safeMethod(r.Method))
		if err != nil {
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		// Each call it relays goes with the permission that allows it, or
		// is refused (nodeproxy.User) - and the node checks it again.
		ctx := nodeproxy.WithUser(r.Context(), u)
		page.ServeHTTP(w, r.WithContext(ctx))
	})(w, r)
}

// nodeUserFor is whom p's calls to node n go as - the node page's rule,
// shared with the AI assistant: p must reach a permission on n (its
// role, or a grant whose labels n has - its hypervisor's too), a change
// needs the operator role on it, and a node that doesn't trust the
// fleet yet is reached with its service credential, an admin's: only
// an admin may use it until it's updated.
func (a *app) nodeUserFor(p principal, n *store.Node, change bool) (nodeproxy.User, error) {
	l := a.nodeLabels(n)
	if !p.sees(l) {
		return nodeproxy.User{}, errors.New(p.User + " reaches no permission on this node")
	}
	if change && !p.mayOn(l, auth.Operator, "") {
		return nodeproxy.User{}, errors.New("changing this node needs the operator role on it: " + p.User + " may only read")
	}
	if !n.TrustsFleet() && p.Role != auth.Admin {
		return nodeproxy.User{}, errors.New("this node doesn't trust the fleet yet - the Controller reaches it as admin: only an admin opens its page until it's updated")
	}
	return p.nodeUser(l), nil
}

// nodePage is node id's page handler, made once.
func (a *app) nodePage(id string) (http.Handler, error) {
	a.pagesMu.Lock()
	defer a.pagesMu.Unlock()
	if h, ok := a.pages[id]; ok {
		return h, nil
	}
	n, _ := a.store.Get(id)
	h, err := nodeproxy.Handler(n, a.store)
	if err != nil {
		return nil, err
	}
	if a.pages == nil {
		a.pages = map[string]http.Handler{}
	}
	a.pages[id] = h
	return h, nil
}

// forgetNodePage drops a removed node's page.
func (a *app) forgetNodePage(id string) {
	a.pagesMu.Lock()
	delete(a.pages, id)
	a.pagesMu.Unlock()
}
