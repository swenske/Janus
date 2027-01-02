package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/geo"
)

func TestGeoAPI(t *testing.T) {
	src := httptest.NewServer(http.StripPrefix("/", http.FileServer(http.Dir("internal/geo/testdata"))))
	t.Cleanup(src.Close)
	a := newAuthApp(t)
	var err error
	if a.geo, err = geo.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	root, rita := a.login(t, "root", "root-password"), a.login(t, "rita", "rita-password")

	lookup := "/api/geo/lookup?addresses=198.51.100.7,2001:db8::/48,10.0.0.1"
	if code, body := a.req(t, "GET", lookup, rita, nil); code != 200 || !strings.Contains(body, `"enabled":false`) {
		t.Fatalf("off: %d %s", code, body)
	}
	if code, _ := a.req(t, "POST", "/api/geo/refresh", root, nil); code != http.StatusConflict {
		t.Fatalf("refresh while off: %d", code)
	}
	if code, body := a.req(t, "PUT", "/api/geo", root, map[string]any{"enabled": true, "country_url": "ftp://x/y"}); code != http.StatusBadRequest {
		t.Fatalf("a bad address: %d %s", code, body)
	}
	if code, body := a.req(t, "PUT", "/api/geo", root, map[string]any{"enabled": true, "country_url": src.URL + "/country.mmdb", "asn_url": src.URL + "/asn.mmdb"}); code != 200 {
		t.Fatalf("on: %d %s", code, body)
	}
	if code, body := a.req(t, "POST", "/api/geo/refresh", root, nil); code != 200 || strings.Contains(body, `"error"`) {
		t.Fatalf("refresh: %d %s", code, body)
	}
	code, body := a.req(t, "GET", lookup, rita, nil)
	for _, want := range []string{`"enabled":true`, `"dbip":true`, `"198.51.100.7":{"country":"FR","asn":64500,"org":"Example Net"}`, `"2001:db8::/48":{"country":"DE"`} {
		if code != 200 || !strings.Contains(body, want) {
			t.Errorf("%d %s\nwants %s", code, body, want)
		}
	}
	if strings.Contains(body, "10.0.0.1") {
		t.Errorf("a private address has a place: %s", body)
	}
	if code, _ := a.req(t, "GET", "/api/geo/lookup?addresses=nonsense", rita, nil); code != http.StatusBadRequest {
		t.Errorf("nonsense: %d", code)
	}
	if code, _ := a.req(t, "GET", "/api/geo/lookup?addresses="+strings.Repeat("192.0.2.1,", 201), rita, nil); code != http.StatusBadRequest {
		t.Errorf("too many: %d", code)
	}
}
