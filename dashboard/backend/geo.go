package main

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/swenske/Janus/dashboard/backend/internal/auth"
	"github.com/swenske/Janus/dashboard/backend/internal/geo"
)

// Where an address comes from (internal/geo, docs/guide/security-
// extension.md): the nodes' Security pages ask the Controller, which
// reads its own copy of the databases - the nodes have nothing to do
// with it.

// maxGeoLookup bounds the addresses of one question.
const maxGeoLookup = 200

func (a *app) registerGeoRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/geo", a.gate(auth.Admin, auth.Admin, a.handleGeo))
	mux.HandleFunc("PUT /api/geo", a.gate(auth.Admin, auth.Admin, a.handleGeoSet))
	mux.HandleFunc("POST /api/geo/refresh", a.gate(auth.Admin, auth.Admin, a.handleGeoRefresh))
	// Anyone signed in: a public database, nothing of a node's.
	mux.HandleFunc("GET /api/geo/lookup", a.gate(anyone, anyone, a.handleGeoLookup))
}

func (a *app) handleGeo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.geo.Status())
}

func (a *app) handleGeoSet(w http.ResponseWriter, r *http.Request) {
	var set geo.Settings
	if !decodeBody(w, r, &set) {
		return
	}
	if err := set.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.geo.Set(set); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a.geo.Status())
}

// handleGeoRefresh answers once both databases were fetched, or failed
// to be: each one's error says so.
func (a *app) handleGeoRefresh(w http.ResponseWriter, r *http.Request) {
	if !a.geo.Status().Enabled {
		writeError(w, http.StatusConflict, "the country and operator of addresses are off: turn them on first")
		return
	}
	a.geo.Refresh(r.Context(), true)
	writeJSON(w, http.StatusOK, a.geo.Status())
}

// geoAnswer is GET /api/geo/lookup's: Places holds the addresses
// something is known of, as they were asked.
type geoAnswer struct {
	Enabled bool                 `json:"enabled"`
	Places  map[string]geo.Place `json:"places"`
	// DBIP: the data is DB-IP's, whose licence asks for a link.
	DBIP bool `json:"dbip"`
}

func (a *app) handleGeoLookup(w http.ResponseWriter, r *http.Request) {
	st := a.geo.Status()
	out := geoAnswer{Enabled: st.Enabled, Places: map[string]geo.Place{}}
	out.DBIP = strings.HasPrefix(st.Country.Name, "DBIP") || strings.HasPrefix(st.ASN.Name, "DBIP")
	asked := strings.FieldsFunc(r.URL.Query().Get("addresses"), func(c rune) bool { return c == ',' })
	if len(asked) > maxGeoLookup {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%d addresses at most in one request", maxGeoLookup))
		return
	}
	for _, s := range asked {
		addr, err := netip.ParseAddr(s)
		if err != nil {
			// A prefix: where its first address belongs.
			p, perr := netip.ParsePrefix(s)
			if perr != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("%q is neither an address nor a prefix", s))
				return
			}
			addr = p.Addr()
		}
		if p := a.geo.Lookup(addr); p != (geo.Place{}) {
			out.Places[s] = p
		}
	}
	writeJSON(w, http.StatusOK, out)
}
