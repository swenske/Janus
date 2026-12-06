package nodeproxy

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/pki"
)

// TestRelayUpgradeRefusesNonAdmin: the relay refuses a caller who may not
// upgrade the node before it fetches anything, so it can't be used as an
// SSRF oracle (security review 2026-11-05 #11).
func TestRelayUpgradeRefusesNonAdmin(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/lifecycle/upgrade-relay", strings.NewReader(`{"reference":"http://10.0.0.1/bundle"}`))
	req = req.WithContext(WithUser(req.Context(), User{Name: "op", Perms: []Perm{{Role: pki.RoleOperator}}}))
	rec := httptest.NewRecorder()
	handleUpgradeRelay(rec, req, &store.Node{ID: "n1", Name: "n1"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("an operator wasn't refused before the fetch: %d %s", rec.Code, rec.Body)
	}
}

// fakeLifecycle plays the node: it keeps what's uploaded and records the
// Upgrade it's asked for.
type fakeLifecycle struct {
	janusv1alpha1.UnimplementedLifecycleServiceServer
	mu       sync.Mutex
	files    map[string][]byte
	upgrades []*janusv1alpha1.UpgradeRequest
}

func (f *fakeLifecycle) UploadReleaseFile(stream grpc.ClientStreamingServer[janusv1alpha1.UploadReleaseFileRequest, janusv1alpha1.UploadReleaseFileResponse]) error {
	var name string
	var data []byte
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if req.GetFilename() != "" {
			name = req.GetFilename()
		}
		data = append(data, req.GetChunk()...)
	}
	f.mu.Lock()
	f.files[name] = data
	f.mu.Unlock()
	return stream.SendAndClose(&janusv1alpha1.UploadReleaseFileResponse{StagingDir: "/etc/.state/upgrade-incoming", BytesWritten: uint64(len(data))})
}

func (f *fakeLifecycle) Upgrade(req *janusv1alpha1.UpgradeRequest, stream grpc.ServerStreamingServer[janusv1alpha1.UpgradeResponse]) error {
	f.mu.Lock()
	f.upgrades = append(f.upgrades, req)
	f.mu.Unlock()
	_ = stream.Send(&janusv1alpha1.UpgradeResponse{Stage: "writing-data", Progress: 0.4, Message: "writing slot B"})
	return stream.Send(&janusv1alpha1.UpgradeResponse{Stage: "rebooting", Progress: 1, Message: "rebooting into slot B"})
}

func fakeNode(t *testing.T) (*fakeLifecycle, janusv1alpha1.LifecycleServiceClient) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	fake := &fakeLifecycle{files: map[string][]byte{}}
	janusv1alpha1.RegisterLifecycleServiceServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return fake, janusv1alpha1.NewLifecycleServiceClient(conn)
}

// bundleServer serves a release bundle, the rootfs big enough to take
// several reads.
func bundleServer(t *testing.T) (*httptest.Server, map[string][]byte) {
	t.Helper()
	files := map[string][]byte{
		"rootfs.squashfs": []byte(strings.Repeat("squashfs", 300000)),
		"rootfs.verity":   []byte("verity"),
		"uki-a.efi":       []byte("uki a"),
		"uki-b.efi":       []byte("uki b"),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[strings.TrimPrefix(r.URL.Path, "/bundle/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv, files
}

func relayLines(t *testing.T, rec *httptest.ResponseRecorder) []relayProgress {
	t.Helper()
	var lines []relayProgress
	sc := bufio.NewScanner(rec.Body)
	for sc.Scan() {
		var p relayProgress
		if err := json.Unmarshal(sc.Bytes(), &p); err != nil {
			t.Fatalf("not an NDJSON line: %q", sc.Text())
		}
		lines = append(lines, p)
	}
	return lines
}

func TestRelayUpgrade(t *testing.T) {
	fake, client := fakeNode(t)
	srv, files := bundleServer(t)
	sum := sha256.Sum256(files["rootfs.squashfs"])
	rec := httptest.NewRecorder()

	relayUpgrade(context.Background(), client, srv.URL+"/bundle", relayRequest{SHA256: hex.EncodeToString(sum[:]), WaitForHealth: true, AllowSchematicChange: true}, newProgressWriter(rec))

	lines := relayLines(t, rec)
	if last := lines[len(lines)-1]; last.Stage != "done" || last.Message != "rebooting into slot B" {
		t.Fatalf("last line %+v (all: %+v)", last, lines)
	}
	for name, want := range files {
		if string(fake.files[name]) != string(want) {
			t.Errorf("the node got %d bytes of %s, want %d", len(fake.files[name]), name, len(want))
		}
	}
	// Progress per file, the last report counting every byte.
	var squashDone bool
	for _, l := range lines {
		if l.Stage == "download" && l.File == "rootfs.squashfs" && l.Bytes == int64(len(files["rootfs.squashfs"])) && l.Total == l.Bytes {
			squashDone = true
		}
	}
	if !squashDone {
		t.Errorf("no complete progress report for rootfs.squashfs: %+v", lines)
	}
	if len(fake.upgrades) != 1 {
		t.Fatalf("%d upgrades", len(fake.upgrades))
	}
	up := fake.upgrades[0]
	if up.GetSource().GetReference() != "/etc/.state/upgrade-incoming" || up.GetSource().GetSha256() != hex.EncodeToString(sum[:]) || !up.GetSource().GetAllowSchematicChange() || !up.GetWaitForHealth() {
		t.Fatalf("Upgrade request %+v", up)
	}
	var sawNodeStage bool
	for _, l := range lines {
		if l.Stage == "writing-data" && l.Percent == 40 {
			sawNodeStage = true
		}
	}
	if !sawNodeStage {
		t.Errorf("the node's stages weren't passed on: %+v", lines)
	}
}

func TestRelayUpgradeWrongSHA256(t *testing.T) {
	fake, client := fakeNode(t)
	srv, _ := bundleServer(t)
	rec := httptest.NewRecorder()
	relayUpgrade(context.Background(), client, srv.URL+"/bundle", relayRequest{SHA256: strings.Repeat("0", 64)}, newProgressWriter(rec))
	lines := relayLines(t, rec)
	if last := lines[len(lines)-1]; last.Stage != "error" || !strings.Contains(last.Message, "isn't the one expected") {
		t.Fatalf("last line %+v", last)
	}
	if len(fake.upgrades) != 0 {
		t.Fatal("a bundle with the wrong sha256 was installed")
	}
}

func TestRelayUpgradeMissingFile(t *testing.T) {
	fake, client := fakeNode(t)
	srv, _ := bundleServer(t)
	rec := httptest.NewRecorder()
	relayUpgrade(context.Background(), client, srv.URL+"/elsewhere", relayRequest{}, newProgressWriter(rec))
	lines := relayLines(t, rec)
	if last := lines[len(lines)-1]; last.Stage != "error" || !strings.Contains(last.Message, "rootfs.squashfs") || !strings.Contains(last.Message, "404") {
		t.Fatalf("last line %+v", last)
	}
	if len(fake.upgrades) != 0 {
		t.Fatal("upgraded without a bundle")
	}
}

func TestRelayRouteRefusesBadReference(t *testing.T) {
	mux := http.NewServeMux()
	registerLifecycleRoutes(mux, nil)
	for _, ref := range []string{"", "/etc/.state/x", "ftp://example.invalid/b"} {
		rec := httptest.NewRecorder()
		body, _ := json.Marshal(map[string]string{"reference": ref})
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/lifecycle/upgrade-relay", strings.NewReader(string(body))))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("reference %q: %d %s", ref, rec.Code, rec.Body)
		}
	}
}

// RelayUpgrade's push for the Controller's own jobs (#782): the bundle
// pushed, the node installing it from its staging directory, what it
// said last returned - and a bundle that isn't the one expected never
// installed.
func TestRelayTo(t *testing.T) {
	fake, client := fakeNode(t)
	srv, files := bundleServer(t)
	sum := sha256.Sum256(files["rootfs.squashfs"])
	src := &janusv1alpha1.ImageSource{Reference: srv.URL + "/bundle", Sha256: hex.EncodeToString(sum[:]), AllowSchematicChange: true}
	how, err := relayTo(context.Background(), client, srv.URL+"/bundle", src, janusv1alpha1.RebootMode_REBOOT_MODE_KEXEC)
	if err != nil || how != "rebooting into slot B" {
		t.Fatalf("%q, %v", how, err)
	}
	for name, want := range files {
		if string(fake.files[name]) != string(want) {
			t.Errorf("the node got %d bytes of %s, want %d", len(fake.files[name]), name, len(want))
		}
	}
	up := fake.upgrades[0]
	if up.GetSource().GetReference() != "/etc/.state/upgrade-incoming" || up.GetSource().GetSha256() != src.Sha256 || !up.GetSource().GetAllowSchematicChange() ||
		!up.GetWaitForHealth() || up.GetRebootMode() != janusv1alpha1.RebootMode_REBOOT_MODE_KEXEC {
		t.Fatalf("Upgrade request %+v", up)
	}

	src.Sha256 = strings.Repeat("0", 64)
	if _, err := relayTo(context.Background(), client, srv.URL+"/bundle", src, 0); err == nil || !strings.Contains(err.Error(), "isn't the one expected") {
		t.Errorf("the wrong bundle: %v", err)
	}
	if _, err := relayTo(context.Background(), client, srv.URL+"/elsewhere", src, 0); err == nil || !strings.Contains(err.Error(), "rootfs.squashfs: download") {
		t.Errorf("no bundle: %v", err)
	}
	if len(fake.upgrades) != 1 {
		t.Errorf("%d upgrades", len(fake.upgrades))
	}
	if _, err := RelayUpgrade(context.Background(), &store.Node{ID: "n"}, &janusv1alpha1.ImageSource{Reference: "/etc/.state/upgrade-incoming"}, 0); err == nil || !strings.Contains(err.Error(), "isn't a bundle's http(s):// base URL") {
		t.Errorf("a local reference: %v", err)
	}
}

// CantFetch knows the node's words for a bundle it couldn't download.
func TestCantFetch(t *testing.T) {
	err := errors.New(`uki-b.efi: GET https://janus.example/u/uki-b.efi: dial tcp: network is unreachable - 5 tries - if the node can't reach that server, have the Controller push the bundle to it (Update, "The Controller pushes it") or upload it (janusctl lifecycle upload-release)`)
	if why, ok := CantFetch(err); !ok || why != "uki-b.efi: GET https://janus.example/u/uki-b.efi: dial tcp: network is unreachable - 5 tries" {
		t.Errorf("%q %v", why, ok)
	}
	for _, err := range []error{nil, errors.New("uki-b.efi: signature: not signed by a Janus release key"), errors.New("rootfs.squashfs is Janus v2026.12.01-3, which doesn't know settings this node uses")} {
		if _, ok := CantFetch(err); ok {
			t.Errorf("%v taken for a download that failed", err)
		}
	}
}

// The relay follows a redirect to the same host, or over https to
// GitHub's release assets - every release download on GitHub redirects
// there - and nowhere else (JANUS-2026-014).
func TestRelayRedirect(t *testing.T) {
	from := func(raw string) []*http.Request {
		r, _ := http.NewRequest(http.MethodGet, raw, nil)
		return []*http.Request{r}
	}
	to := func(raw string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, raw, nil)
		return r
	}
	gh := from("https://github.com/swenske/Janus/releases/download/v2026.12.03/uki-b.efi")
	for _, c := range []struct {
		via  []*http.Request
		to   string
		want bool
	}{
		{gh, "https://release-assets.githubusercontent.com/github-production-release-asset/1/2?sig=x", true},
		{gh, "https://objects.githubusercontent.com/github-production-release-asset-2e65be/1/2", true},
		{from("https://janus.sw-servers.net/api/v1/images/x/v2026.12.03/amd64/uki-b.efi"), "https://github.com/swenske/Janus/releases/download/v2026.12.03/uki-b.efi", true},
		{from("http://10.0.0.5:8000/bundle/uki-b.efi"), "http://10.0.0.5:8000/elsewhere/uki-b.efi", true},
		{gh, "http://release-assets.githubusercontent.com/x", false},
		{gh, "https://release-assets.githubusercontent.com:8443/x", false},
		{gh, "https://169.254.169.254/latest/meta-data/", false},
		{gh, "https://release-assets.githubusercontent.com.evil.example/x", false},
		{from("https://bundles.example/u/uki-b.efi"), "http://127.0.0.1:9505/", false},
	} {
		err := relayRedirect(to(c.to), c.via)
		if (err == nil) != c.want {
			t.Errorf("%s -> %s: %v", c.via[0].URL, c.to, err)
		}
	}
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = gh[0]
	}
	if err := relayRedirect(to(gh[0].URL.String()), via); err == nil {
		t.Error("an 11th redirect followed")
	}
}
