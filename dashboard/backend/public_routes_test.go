package main

import (
	"bytes"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var updateControllerAPIDoc = flag.Bool("update", false, "rewrite docs/private-cloud/controller-api.md from publicRoutes")

// repoRoot is the repository, two directories up from this package.
const repoRoot = "../.."

var routeParam = regexp.MustCompile(`\{[^}]*\}|<[^>]*>`)

// routeKey is a route with its parameters' names left out and no query:
// "PATCH /api/nodes/{}", whatever the docs or the code call them.
func routeKey(method, path string) string {
	path, _, _ = strings.Cut(path, "?")
	return method + " " + routeParam.ReplaceAllString(path, "{}")
}

func publicKeys(t *testing.T) map[string]bool {
	t.Helper()
	keys := map[string]bool{}
	for _, g := range publicRoutes {
		for _, r := range g.Routes {
			method, path, ok := strings.Cut(r.Pattern, " ")
			if !ok || !strings.HasPrefix(path, "/") {
				t.Fatalf("%q: a public route is \"METHOD /path\"", r.Pattern)
			}
			k := routeKey(method, path)
			if keys[k] {
				t.Errorf("%s listed twice", r.Pattern)
			}
			keys[k] = true
			if r.What == "" || !strings.HasSuffix(r.What, ".") {
				t.Errorf("%s: say what it is for, in a sentence", r.Pattern)
			}
		}
	}
	return keys
}

// Each public route reaches an API handler of the main port - never the
// page's catch-all, never another method's route.
func TestPublicRoutesAreServed(t *testing.T) {
	a := newAuthApp(t)
	mux := a.routes(http.NotFoundHandler())
	example := strings.NewReplacer("{fingerprint...}", "SHA256:x", "{n}", "1")
	for _, g := range publicRoutes {
		for _, r := range g.Routes {
			method, path, _ := strings.Cut(r.Pattern, " ")
			p := routeParam.ReplaceAllString(example.Replace(path), "x")
			_, pattern := mux.Handler(httptest.NewRequest(method, p, nil))
			if pattern == "" || pattern == "/" {
				t.Errorf("%s: no route serves %s %s", r.Pattern, method, p)
				continue
			}
			if m, _, ok := strings.Cut(pattern, " "); ok && m != method {
				t.Errorf("%s: %s %s reaches %q", r.Pattern, method, p, pattern)
			}
		}
	}
}

// Every call the Terraform provider makes is public: a provider keeps
// working against the Controllers released after it.
func TestPublicRoutesCoverTheProvider(t *testing.T) {
	keys := publicKeys(t)
	src, err := os.ReadFile(filepath.Join(repoRoot, "terraform-provider-janus/internal/client/client.go"))
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`c\.do\(ctx, http\.Method(\w+), ("[^"]*"(?:\+url\.PathEscape\(\w+\)(?:\+"[^"]*")?)*)`)
	escaped := regexp.MustCompile(`"\+url\.PathEscape\(\w+\)(\+")?`)
	found := 0
	for _, m := range call.FindAllStringSubmatch(string(src), -1) {
		path := strings.Trim(escaped.ReplaceAllStringFunc(m[2], func(s string) string {
			if strings.HasSuffix(s, `+"`) {
				return "{id}"
			}
			return `{id}"`
		}), `"`)
		found++
		if k := routeKey(strings.ToUpper(m[1]), path); !keys[k] {
			t.Errorf("the Terraform provider calls %s, which isn't in publicRoutes", k)
		}
	}
	if found < 20 {
		t.Fatalf("found %d calls in the provider's client: the pattern no longer matches it", found)
	}
}

// Every Controller route janusctl names is public, for one method at
// least: an older or newer janusctl keeps logging in.
func TestPublicRoutesCoverJanusctl(t *testing.T) {
	paths := map[string]bool{}
	for k := range publicKeys(t) {
		_, p, _ := strings.Cut(k, " ")
		paths[p] = true
	}
	files, err := filepath.Glob(filepath.Join(repoRoot, "cmd/janusctl/*.go"))
	if err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile(`"(/api/[a-z0-9/_-]+)"`)
	found := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range literal.FindAllStringSubmatch(string(src), -1) {
			found++
			if p := strings.TrimSuffix(m[1], "/"); !paths[p] && !paths[p+"/{}"] {
				t.Errorf("%s: janusctl calls %s, which isn't in publicRoutes", filepath.Base(f), m[1])
			}
		}
	}
	if found < 5 {
		t.Fatalf("found %d Controller paths in janusctl: the pattern no longer matches them", found)
	}
}

// operatorDocs are the pages that show operators the Controller's API.
var operatorDocs = []string{
	"dashboard/README.md",
	"docs/hypervisors.md",
	"docs/terraform.md",
	"docs/metrics.md",
	"docs/provisioning-a-node.md",
	"docs/guide/*.md",
	"docs/private-cloud/*.md",
}

// Every route the operators' documentation shows is public: what the
// docs teach a script to call keeps working.
func TestPublicRoutesCoverTheDocs(t *testing.T) {
	keys := publicKeys(t)
	const method = `(?:GET|POST|PUT|PATCH|DELETE)`
	route := regexp.MustCompile(`\b(` + method + "(?:[`, /]+" + method + ")*)[` ]+(/(?:api|nodes)/[^\\s`\"'),|]*)")
	methods := regexp.MustCompile(method)
	found := 0
	for _, glob := range operatorDocs {
		files, err := filepath.Glob(filepath.Join(repoRoot, glob))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if filepath.Base(f) == "controller-api.md" {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range route.FindAllStringSubmatch(string(src), -1) {
				path := strings.TrimRight(m[2], ".:;")
				for _, meth := range methods.FindAllString(m[1], -1) {
					found++
					if k := routeKey(meth, path); !keys[k] {
						t.Errorf("%s shows %s %s, which isn't in publicRoutes", strings.TrimPrefix(f, repoRoot+"/"), meth, path)
					}
				}
			}
		}
	}
	if found < 60 {
		t.Fatalf("found %d routes in the docs: the pattern no longer matches them", found)
	}
}

// docs/private-cloud/controller-api.md is generated from publicRoutes.
func TestControllerAPIDoc(t *testing.T) {
	var b bytes.Buffer
	b.WriteString(`<!-- Generated from dashboard/backend/public_routes.go: go test ./dashboard/backend -run TestControllerAPIDoc -update -->

# Controller API

The Controller's HTTP routes a program may rely on from one release to
the next - the Terraform provider, ` + "`janusctl`" + `, scripts and the
automation these pages show. Every other route serves the Controller's
own pages and may change with them.

- **Reaching it**: the Controller's main port, over HTTPS, with an API
  token sent as ` + "`Authorization: Bearer janus_...`" + ` - made on the
  **Tokens** tab, acting as its account with its role or a lower one
  ([automated deployment](automation.md#the-controllers-api)). A few
  routes take a session only: they say so.
- **What's kept**: a public route keeps its method, its path, the JSON
  fields it reads and answers, and its status codes. It is removed only
  after the release notes announced it deprecated, two stable releases
  before.
- **What may change**: an answer may gain fields - ignore those you
  don't know. A request naming a field the Controller doesn't know is
  refused with ` + "`400`" + `: an option a newer client relies on is
  never silently ignored by an older Controller.
- **Errors** are ` + "`{\"error\": \"...\"}`" + ` with the status; a role
  that may not make the call gets ` + "`403`" + `.
- **The fields**: each guide's tables, linked from each section below.
`)
	for _, g := range publicRoutes {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n\n| Route | What it does |\n|---|---|\n", g.Title, g.Intro)
		for _, r := range g.Routes {
			fmt.Fprintf(&b, "| `%s` | %s |\n", r.Pattern, r.What)
		}
	}
	file := filepath.Join(repoRoot, "docs/private-cloud/controller-api.md")
	if *updateControllerAPIDoc {
		if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(have, b.Bytes()) {
		t.Fatalf("docs/private-cloud/controller-api.md isn't what publicRoutes says: go test ./dashboard/backend -run TestControllerAPIDoc -update")
	}
}
