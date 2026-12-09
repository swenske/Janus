package main

import (
	"net/http"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/settings"
)

// An account's own AI connectors (settings/personal.go): its own key,
// its own local model - when the policy lets users add them.

type aiMyConnectors struct {
	// Allowed: the policy lets users add their own.
	Allowed bool `json:"allowed"`
	// PrivateHosts: the private addresses they may reach (every public
	// one may).
	PrivateHosts []string             `json:"private_hosts"`
	Connectors   []settings.Connector `json:"connectors"`
	// HasKey: the connectors whose key is saved (it never comes back).
	HasKey map[string]bool `json:"has_key"`
}

func (a *app) myConnectors(account string, l []settings.Connector) aiMyConnectors {
	pol := a.ai.settings.Get().Policy
	out := aiMyConnectors{Allowed: pol.Personal, PrivateHosts: pol.PrivateHosts, Connectors: []settings.Connector{}, HasKey: map[string]bool{}}
	if out.PrivateHosts == nil {
		out.PrivateHosts = []string{}
	}
	for _, c := range l {
		out.HasKey[c.ID] = c.APIKey != ""
		c.APIKey = ""
		out.Connectors = append(out.Connectors, c)
	}
	return out
}

func (a *app) handleAIMine(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	l, err := a.ai.settings.PersonalSaved(p.User)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a.myConnectors(p.User, l))
}

func (a *app) handleAIMineSet(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	var in struct {
		Connectors []settings.Connector `json:"connectors"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	l, err := a.ai.settings.SetPersonal(p.User, in.Connectors)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a.myConnectors(p.User, l))
}

// handleAIMineTest lists a connector's models before it's saved - with
// the account's saved key for the same destination, through the same
// address check.
func (a *app) handleAIMineTest(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	var c settings.Connector
	if !decodeBody(w, r, &c) {
		return
	}
	saved, err := a.ai.settings.PersonalSaved(p.User)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s := settings.Settings{Connectors: []settings.Connector{c}}
	s.MergeSecrets(settings.Settings{Connectors: saved})
	c, err = a.ai.settings.Guarded(s.Connectors[0])
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	testConnector(w, r, c)
}
