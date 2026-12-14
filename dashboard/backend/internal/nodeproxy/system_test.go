package nodeproxy

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	pkcs12 "software.sslmate.com/src/go-pkcs12"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/cpufeatures"
	"github.com/swenske/Janus/internal/pki"
)

func TestParseStatCSV(t *testing.T) {
	raw, err := os.ReadFile("../../../../internal/api/testdata/show-stat.csv")
	if err != nil {
		t.Fatal(err)
	}
	table, err := parseStatCSV(raw)
	if err != nil {
		t.Fatal(err)
	}
	if table.Columns[0] != "pxname" || table.Columns[1] != "svname" {
		t.Errorf("columns start %v", table.Columns[:2])
	}
	if len(table.Rows) != 5 || table.Rows[1][0] != "web" || table.Rows[1][1] != "web1" {
		t.Errorf("rows = %d, second row starts %v", len(table.Rows), table.Rows[1][:2])
	}
	empty, err := parseStatCSV(nil)
	if err != nil || len(empty.Rows) != 0 {
		t.Errorf("empty CSV = %+v, %v", empty, err)
	}
}

func TestEncodePFXRoundTrip(t *testing.T) {
	ca, err := pki.NewCA("test CA")
	if err != nil {
		t.Fatal(err)
	}
	certPEM, keyPEM, err := ca.Issue(pki.IssueOptions{CommonName: "operator", Roles: []string{"os:reader"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	if err != nil {
		t.Fatal(err)
	}
	pfx, err := encodePFX(ca.CertPEM, certPEM, keyPEM, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	key, cert, caCerts, err := pkcs12.DecodeChain(pfx, "s3cret")
	if err != nil {
		t.Fatalf("the .pfx doesn't decode with its password: %v", err)
	}
	if key == nil || cert.Subject.CommonName != "operator" || len(caCerts) != 1 || caCerts[0].Subject.CommonName != "test CA" {
		t.Errorf("decoded %v / %v / %v", key != nil, cert.Subject, caCerts)
	}
	block, _ := pem.Decode(certPEM)
	orig, _ := x509.ParseCertificate(block.Bytes)
	if !orig.Equal(cert) {
		t.Error("certificate changed through the .pfx")
	}
	if _, _, _, err := pkcs12.DecodeChain(pfx, "wrong"); err == nil {
		t.Error("wrong password accepted")
	}
}

type flushRecorder struct{ *httptest.ResponseRecorder }

func (f flushRecorder) Flush() {}

func TestSSESendFraming(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	s, ok := newSSE(flushRecorder{rec}, req)
	if !ok {
		t.Fatal("newSSE failed")
	}
	_ = s.send("", "line one\nline two")
	_ = s.send("failure", "boom")
	got := rec.Body.String()
	if want := "data: line one\ndata: line two\n\nevent: failure\ndata: boom\n\n"; got != want {
		t.Errorf("SSE body =\n%q\nwant\n%q", got, want)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestGRPCHTTPStatus(t *testing.T) {
	for code, want := range map[codes.Code]int{
		codes.InvalidArgument: 400, codes.FailedPrecondition: 400, codes.NotFound: 404,
		codes.PermissionDenied: 403, codes.Unimplemented: 501, codes.DeadlineExceeded: 504, codes.ResourceExhausted: 429, codes.Unknown: 502,
	} {
		if got := grpcHTTPStatus(status.Error(code, "x")); got != want {
			t.Errorf("%v -> %d, want %d", code, got, want)
		}
	}
}

func TestSummarizeCPUs(t *testing.T) {
	// A hybrid chip: four big cores at 2.4 GHz, four little ones.
	r := &janusv1alpha1.CPUInfoResponse{Cores: 8, Sockets: 1}
	for i := range 8 {
		c := &janusv1alpha1.CPUInfo{Processor: uint32(i), ModelName: "ARM Cortex-A76", Mhz: 2400}
		if i >= 4 {
			c.ModelName, c.Mhz = "ARM Cortex-A55", 1800
		}
		r.Cpus = append(r.Cpus, c)
	}
	got := summarizeCPUs(r, "arm64")
	if got.Count != 8 || got.Cores != 8 || got.Sockets != 1 || got.MaxMHz != 2400 || len(got.Models) != 2 ||
		got.Models[0] != (cpuModel{"ARM Cortex-A76", 4}) || got.Models[1] != (cpuModel{"ARM Cortex-A55", 4}) {
		t.Errorf("summarizeCPUs(hybrid) = %+v", got)
	}

	// An older node: no topology, a CPU without a name, no flags - so
	// nothing said of its instruction sets, rather than all missing.
	got = summarizeCPUs(&janusv1alpha1.CPUInfoResponse{Cpus: []*janusv1alpha1.CPUInfo{{Processor: 0}}}, "amd64")
	if got.Count != 1 || got.Cores != 0 || len(got.Models) != 1 || got.Models[0].Name != "unknown" || got.Features != nil || got.Virtual {
		t.Errorf("summarizeCPUs(old node) = %+v", got)
	}
	out, err := json.Marshal(got)
	if err != nil || strings.Contains(string(out), "features") || strings.Contains(string(out), "virtual") || strings.Contains(string(out), "mitigations") {
		t.Errorf("summarizeCPUs(old node) = %s, %v: features, virtual and mitigations left out", out, err)
	}

	// A node whose image turns the mitigations off: what it is left open
	// to, in the kernel's words.
	got = summarizeCPUs(&janusv1alpha1.CPUInfoResponse{Cpus: []*janusv1alpha1.CPUInfo{{Processor: 0}},
		Mitigations: janusv1alpha1.CPUMitigations_CPU_MITIGATIONS_OFF, Vulnerabilities: []*janusv1alpha1.CPUVulnerability{
			{Name: "meltdown", State: "Not affected"}, {Name: "retbleed", State: "Vulnerable"},
			{Name: "spectre_v2", State: "Vulnerable; IBPB: disabled; STIBP: disabled; PBRSB-eIBRS: Not affected"}}}, "amd64")
	if m := got.Mitigations; m == nil || m.Choice != "off" || m.Counts["vulnerable"] != 2 || m.Counts["not_affected"] != 1 ||
		len(m.Affected) != 2 || m.Affected[0] != (cpuVulnerability{"retbleed", "Vulnerable", "vulnerable"}) {
		t.Errorf("summarizeCPUs(mitigations off) = %+v", got.Mitigations)
	}

	// A Proxmox VE machine with its x86-64-v2-AES model: AES-NI without
	// PCLMULQDQ, a virtual machine.
	v2AES := strings.Fields("fpu sse sse2 pni cx16 hypervisor lahf_lm ssse3 sse4_1 sse4_2 popcnt aes")
	got = summarizeCPUs(&janusv1alpha1.CPUInfoResponse{Cpus: []*janusv1alpha1.CPUInfo{{Processor: 0, ModelName: "QEMU Virtual CPU version 2.5+"}}, Flags: v2AES}, "amd64")
	if !got.Virtual || len(got.Features) != len(cpufeatures.Catalog("amd64")) || cpufeatures.Present(got.Features, cpufeatures.AESGCM) {
		t.Errorf("summarizeCPUs(x86-64-v2-AES) = %+v", got)
	}
	out, _ = json.Marshal(got.Features[1])
	if want := `{"id":"aes-gcm","name":"AES-GCM in hardware","flags":["aes","pclmulqdq"],`; !strings.HasPrefix(string(out), want) ||
		!strings.HasSuffix(string(out), `"present":false,"missing":["pclmulqdq"]}`) {
		t.Errorf("the page gets %s", out)
	}
}
