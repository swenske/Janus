package main

import (
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/swenske/Janus/internal/variants"
)

// securityDoc is a release's security.json: what it fixes since the
// previous release. The release workflow attaches it; the Controller
// reads it to tell which nodes miss security fixes.
type securityDoc struct {
	Version  string `json:"version"`
	Previous string `json:"previous"`
	// MaxSeverity of the fixes that apply to Janus; "none" without any.
	MaxSeverity string         `json:"max_severity"`
	Updates     []updateRecord `json:"updates"`
}

// updateRecord is one upstream component (or Go module, npm package)
// updated by the release.
type updateRecord struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// Target is what runs it: "node", "controller" ("extension" and
	// "firmware" components are on nodes too). Extension, when set: only
	// nodes with that extension have it.
	Target    string `json:"target"`
	Extension string `json:"extension,omitempty"`
	// Component and Variant: the HAProxy branch or kernel track the
	// record is about ("haproxy" "3.2", "kernel" "stable") - only nodes
	// whose image has it are concerned. Audience says which of those:
	// "default", images whose schematic leaves the choice to the release
	// (they follow its default, from From to To even when To is another
	// variant), "pinned", images whose schematic names Variant. Empty for
	// every other record.
	Component string   `json:"component,omitempty"`
	Variant   string   `json:"variant,omitempty"`
	Audience  []string `json:"audience,omitempty"`
	From      string   `json:"from"`
	To        string   `json:"to"`
	Fixes     []vuln   `json:"fixes,omitempty"`
	// Skipped: security fixes that can't apply to Janus's build.
	Skipped       []vuln `json:"skipped,omitempty"`
	NotApplicable int    `json:"not_applicable,omitempty"`
	FixedBugs     int    `json:"fixed_bugs,omitempty"`
	// FirstParty: vulnerabilities of Janus's own code (security/fixes),
	// From the previous release and To this one.
	FirstParty bool `json:"first_party,omitempty"`
}

func targetOf(k kind) string {
	switch k {
	case kindController:
		return "controller"
	case kindBuild, kindTest:
		return ""
	}
	return "node"
}

// securityNotes compares two git refs (to "" = the working tree). With
// extDir, the Go binaries the extensions built there carry are compared
// with those in the previous release's (shippedUpdates).
func securityNotes(e *env, from, to, version, extDir string) (*securityDoc, error) {
	read := func(ref, path string) ([]byte, error) {
		if ref == "" {
			return readFile(path)
		}
		return gitShow(ref, path)
	}
	oldMk, err := read(from, "versions.mk")
	if err != nil {
		return nil, err
	}
	newMk, err := read(to, "versions.mk")
	if err != nil {
		return nil, err
	}
	oldVars, newVars := parseVersionsMk(oldMk), parseVersionsMk(newMk)
	doc := &securityDoc{Version: version, Previous: from, MaxSeverity: "none"}
	e.ref = to

	for _, c := range components {
		if c.variant != "" {
			continue // variantUpdates, below
		}
		a, b := pinOf(c, oldVars), pinOf(c, newVars)
		target := targetOf(c.kind)
		if a == b || a == "" || b == "" || target == "" {
			continue
		}
		u := updateRecord{Name: c.name, Title: c.title, Target: target, Extension: c.extension, From: a, To: b}
		if _, ok := c.feed.(githubCommit); !ok {
			res := &bumpResult{}
			if err := fixedBetween(e, c, a, b, res); err != nil {
				return nil, fmt.Errorf("%s: %w", c.name, err)
			}
			u.Fixes, u.Skipped, u.NotApplicable, u.FixedBugs = res.Fixed, res.Skipped, res.NotApplicable, res.FixedBugs
		}
		doc.Updates = append(doc.Updates, u)
	}

	oldVariants, err := variantsAt(read, from, oldVars)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", from, err)
	}
	newVariants, err := variantsAt(read, to, newVars)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", or(to, "the working tree"), err)
	}
	vu, err := variantUpdates(e, oldVariants, newVariants)
	if err != nil {
		return nil, err
	}
	doc.Updates = append(doc.Updates, vu...)

	goUpdates, err := goModuleUpdates(e, read, from, to)
	if err != nil {
		return nil, err
	}
	doc.Updates = append(doc.Updates, goUpdates...)
	npmUpdates, err := npmUpdates(e, read, from, to)
	if err != nil {
		return nil, err
	}
	doc.Updates = append(doc.Updates, npmUpdates...)
	if extDir != "" {
		if err := shippedUpdates(e, doc, from, extDir, oldVars, newVars); err != nil {
			return nil, err
		}
	}
	own, err := firstPartyUpdates(func(p string) ([]byte, error) { return read(to, p) }, from, to, version)
	if err != nil {
		return nil, err
	}
	doc.Updates = append(own, doc.Updates...)

	for _, u := range doc.Updates {
		for _, v := range u.Fixes {
			if doc.MaxSeverity == "none" {
				doc.MaxSeverity = "unknown"
			}
			doc.MaxSeverity = maxSeverity(doc.MaxSeverity, v.Severity)
		}
	}
	return doc, nil
}

// goPrograms are the Go programs Janus ships: what runs them, the module
// directory, the main packages.
var goPrograms = []struct {
	target, dir string
	pkgs        []string
}{
	{"node", ".", []string{"./cmd/janusd", "./cmd/janus-acme", "./rootfs/init", "./rootfs/shutdown"}},
	{"client", ".", []string{"./cmd/janusctl"}},
	{"controller", ".", []string{"./dashboard/backend", "./dashboard/updater"}},
	{"client", "terraform-provider-janus", []string{"."}},
}

// linkedModules maps each module (path and version) linked into the
// shipped programs to what runs it ("node", "client", "controller"),
// standard library left out.
func linkedModules() (map[[2]string][]string, error) {
	mods := map[[2]string][]string{}
	for _, p := range goPrograms {
		args := append([]string{"-C", p.dir, "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{end}}{{end}}"}, p.pkgs...)
		out, err := exec.Command("go", args...).Output()
		if err != nil {
			return nil, fmt.Errorf("go list -deps %s: %w", strings.Join(p.pkgs, " "), err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			f := strings.Fields(line)
			if len(f) != 2 {
				continue
			}
			k := [2]string{f[0], f[1]}
			if !slices.Contains(mods[k], p.target) {
				mods[k] = append(mods[k], p.target)
			}
		}
	}
	return mods, nil
}

// goModuleUpdates lists the Go modules compiled into Janus's programs whose
// version changed between the refs - and the Go toolchain, for the standard
// library - with what osv.dev knows the change fixed: one record for each
// target that links the code (goRecords).
func goModuleUpdates(e *env, read func(ref, path string) ([]byte, error), from, to string) ([]updateRecord, error) {
	linked, err := linkedModules()
	if err != nil {
		return nil, err
	}
	update := func(name, a, b string) (*updateRecord, error) { return osvUpdate(e, "Go", name, a, b) }
	var out []updateRecord
	seen := map[string]bool{}
	for _, dir := range []string{".", "terraform-provider-janus"} {
		path := "go.mod"
		if dir != "." {
			path = dir + "/go.mod"
		}
		oldMod, err := read(from, path)
		if err != nil {
			continue // a module the old release didn't have
		}
		newMod, err := read(to, path)
		if err != nil {
			return nil, err
		}
		recs, err := goRecords(dir, goRequires(oldMod), goRequires(newMod), linked, seen, update)
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
	}
	return out, nil
}

// goRecords are the updates of one go.mod (the module in dir), from its
// old requirements to its new ones: a record per target that links the
// code - each target linkedModules found a module in, and for the
// toolchain every target with a program built from dir, since each of
// them links the standard library (#865: the Go toolchain's fixes were
// the nodes' alone, a module's went to one target only, and the
// Controller's own 🔒 badge never saw either). update tells what a
// version change fixed; seen keeps a record already made from another
// go.mod out.
func goRecords(dir string, oldReq, newReq map[string]string, linked map[[2]string][]string, seen map[string]bool, update func(name, from, to string) (*updateRecord, error)) ([]updateRecord, error) {
	var out []updateRecord
	add := func(u *updateRecord, title string, targets []string) {
		for _, t := range goTargets(targets) {
			if key := u.Name + " " + u.To + " " + t; !seen[key] {
				seen[key] = true
				r := *u
				r.Title, r.Target = title, t
				out = append(out, r)
			}
		}
	}
	for _, mod := range sortedKeys(newReq) {
		a, b := oldReq[mod], newReq[mod]
		targets := linked[[2]string{mod, b}]
		if mod == "toolchain" || a == "" || a == b || len(targets) == 0 || allSeen(seen, mod+" "+b, targets) {
			continue
		}
		u, err := update(mod, a, b)
		if err != nil {
			return nil, err
		}
		u.Name = mod
		add(u, mod+" (Go module)", targets)
	}
	if a, b := oldReq["toolchain"], newReq["toolchain"]; a != "" && a != b {
		a, b = strings.TrimPrefix(a, "go"), strings.TrimPrefix(b, "go")
		targets := programTargets(dir)
		if !allSeen(seen, "go "+b, targets) {
			u, err := update("stdlib", a, b)
			if err != nil {
				return nil, err
			}
			u.Name = "go"
			add(u, "Go toolchain (standard library)", targets)
		}
	}
	return out, nil
}

// allSeen reports whether every target already has key's record.
func allSeen(seen map[string]bool, key string, targets []string) bool {
	for _, t := range targets {
		if !seen[key+" "+t] {
			return false
		}
	}
	return true
}

// programTargets are the targets of the programs built from the module in
// dir (goPrograms).
func programTargets(dir string) []string {
	var out []string
	for _, p := range goPrograms {
		if p.dir == dir && !slices.Contains(out, p.target) {
			out = append(out, p.target)
		}
	}
	return out
}

// goRequires reads a go.mod's required module versions, and its
// toolchain under "toolchain".
func goRequires(mod []byte) map[string]string {
	req := map[string]string{}
	inBlock := false
	for _, line := range strings.Split(string(mod), "\n") {
		line, _, _ = strings.Cut(line, "//")
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case f[0] == "toolchain" && len(f) == 2:
			req["toolchain"] = f[1]
		case f[0] == "require" && len(f) == 2 && f[1] == "(":
			inBlock = true
		case f[0] == "require" && len(f) == 3:
			req[f[1]] = f[2]
		case inBlock && f[0] == ")":
			inBlock = false
		case inBlock && len(f) == 2:
			req[f[0]] = f[1]
		}
	}
	return req
}

// goTargets puts targets in the records' order: the nodes, the
// Controller, the clients (janusctl, the Terraform provider).
func goTargets(targets []string) []string {
	var out []string
	for _, t := range []string{"node", "controller", "client"} {
		if slices.Contains(targets, t) {
			out = append(out, t)
		}
	}
	return out
}

// osvUpdate is one package's update, with the osv.dev records that
// affected its old version and no longer affect its new one.
func osvUpdate(e *env, ecosystem, name, from, to string) (*updateRecord, error) {
	q := func(v string) ([]osvVuln, error) {
		return osvQuery(e, map[string]any{"package": map[string]string{"name": name, "ecosystem": ecosystem}, "version": v})
	}
	old, err := q(from)
	if err != nil {
		return nil, err
	}
	cur, err := q(to)
	if err != nil {
		return nil, err
	}
	still := map[string]bool{}
	for _, v := range cur {
		still[v.ID] = true
	}
	u := &updateRecord{Name: name, From: from, To: to}
	for _, v := range old {
		if !still[v.ID] {
			u.Fixes = append(u.Fixes, fromOSV(v))
		}
	}
	enrich(e, u.Fixes)
	sortVulns(u.Fixes)
	return u, nil
}

// npmUpdates lists the Controller frontend's npm packages (production
// ones: what its built pages contain) whose version changed.
func npmUpdates(e *env, read func(ref, path string) ([]byte, error), from, to string) ([]updateRecord, error) {
	const lock = "dashboard/frontend/package-lock.json"
	oldLock, err := read(from, lock)
	if err != nil {
		return nil, nil
	}
	newLock, err := read(to, lock)
	if err != nil {
		return nil, err
	}
	oldPkgs, err := npmPackages(oldLock)
	if err != nil {
		return nil, err
	}
	newPkgs, err := npmPackages(newLock)
	if err != nil {
		return nil, err
	}
	var out []updateRecord
	for _, name := range sortedKeys(newPkgs) {
		a, b := oldPkgs[name], newPkgs[name]
		if a == "" || a == b {
			continue
		}
		u, err := osvUpdate(e, "npm", name, a, b)
		if err != nil {
			return nil, err
		}
		u.Title, u.Target = name+" (Controller frontend)", "controller"
		out = append(out, *u)
	}
	return out, nil
}

// npmPackages reads a package-lock.json (v2/v3) for its non-dev packages.
func npmPackages(lock []byte) (map[string]string, error) {
	var doc struct {
		Packages map[string]struct {
			Version string `json:"version"`
			Dev     bool   `json:"dev"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(lock, &doc); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for path, p := range doc.Packages {
		i := strings.LastIndex(path, "node_modules/")
		if i < 0 || p.Dev || p.Version == "" {
			continue
		}
		out[path[i+len("node_modules/"):]] = p.Version
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// releaseAssetURL is a published release's asset.
var releaseAssetURL = func(tag, name string) string {
	return repoURL + "/releases/download/" + tag + "/" + name
}

// shippedUpdates compares the Go binary each extension carries (amd64) in
// extDir with the one the previous release shipped: govulncheck on both,
// what the old one had and the new one doesn't is fixed - a version bump,
// or the same version rebuilt with a newer Go (node_exporter from source).
// The fixes join the component's update, or make one.
func shippedUpdates(e *env, doc *securityDoc, from, extDir string, oldVars, newVars map[string]string) error {
	for _, c := range components {
		if c.shipped == "" {
			continue
		}
		tar := "extension-" + c.extension + "-amd64.tar"
		oldTar, err := e.f.download(e.ctx, releaseAssetURL(from, tar))
		if err != nil {
			var he *httpError
			if errors.As(err, &he) && he.status == http.StatusNotFound {
				continue // the previous release didn't have it
			}
			return err
		}
		old, err := shippedBinary(e, oldTar, c.shipped, oldVars[c.versionVar])
		if errors.Is(err, errStripped) {
			log.Printf("%s: %s's binary is stripped - compared by version only", c.name, from)
			continue
		} else if err != nil {
			return fmt.Errorf("%s's %s: %w", from, tar, err)
		}
		cur, err := shippedBinary(e, filepath.Join(extDir, tar), c.shipped, newVars[c.versionVar])
		if errors.Is(err, errStripped) {
			log.Printf("%s: the new binary is stripped - compared by version only", c.name)
			continue
		} else if err != nil {
			return fmt.Errorf("%s: %w", tar, err)
		}
		still := map[string]bool{}
		for _, v := range cur.vulns {
			still[v.ID] = true
		}
		var fixed []vuln
		for _, v := range old.vulns {
			if !still[v.ID] {
				fixed = append(fixed, v)
			}
		}
		if len(fixed) == 0 {
			continue
		}
		enrich(e, fixed)
		u := findUpdate(doc, c.name)
		if u == nil {
			doc.Updates = append(doc.Updates, updateRecord{Name: c.name, Title: c.title, Target: targetOf(c.kind),
				Extension: c.extension, From: old.label(), To: cur.label()})
			u = &doc.Updates[len(doc.Updates)-1]
		}
		have := map[string]bool{}
		for _, v := range u.Fixes {
			have[v.ID] = true
		}
		for _, v := range fixed {
			if !have[v.ID] {
				u.Fixes = append(u.Fixes, v)
			}
		}
		sortVulns(u.Fixes)
	}
	return nil
}

func findUpdate(doc *securityDoc, name string) *updateRecord {
	for i := range doc.Updates {
		if doc.Updates[i].Name == name {
			return &doc.Updates[i]
		}
	}
	return nil
}

// errStripped: a binary without its symbol table, which govulncheck can't
// tell what it reaches from (consul's extension strips it). The component
// is then compared by version only - right for an upstream binary, whose
// version says what's in it.
var errStripped = errors.New("stripped binary")

// shipped is a Go binary an extension carries: what built it, and what
// govulncheck finds it reaches.
type shipped struct {
	version, goVersion string
	vulns              []vuln
}

// label is "1.12.1 (Go 1.26.5)".
func (s shipped) label() string {
	return strings.TrimPrefix(s.version, "v") + " (Go " + strings.TrimPrefix(s.goVersion, "go") + ")"
}

// shippedBinary reads a binary out of an extension tar. pinned is its
// version, for a binary that doesn't know its own (built from a module's
// source, it says "(devel)").
func shippedBinary(e *env, tarPath, member, pinned string) (*shipped, error) {
	bin, err := extract(tarPath, member)
	if err != nil {
		return nil, err
	}
	defer os.Remove(bin)
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		return nil, err
	}
	if stripped, err := elfStripped(bin); err != nil {
		return nil, err
	} else if stripped {
		return nil, errStripped
	}
	vs, err := govulncheck(e, "-mode=binary", bin)
	if err != nil {
		return nil, err
	}
	version := info.Main.Version
	if version == "" || version == "(devel)" {
		version = pinned
	}
	return &shipped{version: version, goVersion: info.GoVersion, vulns: vs}, nil
}

// variantPin is a HAProxy branch or kernel track a release offers.
type variantPin struct {
	name, version string
	isDefault     bool
}

// releaseVariants is what a release offers of each component
// ("haproxy", "kernel"), its default included.
type releaseVariants map[string][]variantPin

func (rv releaseVariants) defaultOf(comp string) variantPin {
	for _, v := range rv[comp] {
		if v.isDefault {
			return v
		}
	}
	return variantPin{}
}

func (rv releaseVariants) lookup(comp, name string) (variantPin, bool) {
	for _, v := range rv[comp] {
		if v.name == name {
			return v, true
		}
	}
	return variantPin{}, false
}

// variantsAt reads what a release offers: its variants.mk, or - a
// release from before variants - its one HAProxy and kernel, the
// defaults (the kernel then always the newest longterm).
func variantsAt(read func(ref, path string) ([]byte, error), ref string, vars map[string]string) (releaseVariants, error) {
	vm, err := read(ref, "variants.mk")
	if err != nil {
		rv := releaseVariants{}
		if v := vars["HAPROXY_VERSION"]; v != "" {
			if pv, ok := parseVersion(v); ok {
				rv["haproxy"] = []variantPin{{name: pv.branch(2), version: v, isDefault: true}}
			}
		}
		if v := vars["KERNEL_VERSION"]; v != "" {
			rv["kernel"] = []variantPin{{name: "longterm", version: v, isDefault: true}}
		}
		return rv, nil
	}
	pins, err := read(ref, "versions.mk")
	if err != nil {
		return nil, err
	}
	set, err := variants.Parse(vm, pins)
	if err != nil {
		return nil, err
	}
	rv := releaseVariants{}
	for _, v := range set.All() {
		rv[v.Component] = append(rv[v.Component], variantPin{name: v.Name, version: v.Version, isDefault: v.Default})
	}
	return rv, nil
}

// variantComponent is the component following a variant - one made for
// the occasion when this tree no longer has it (security-notes between
// older refs).
func variantComponent(comp, name string) *component {
	for _, c := range components {
		if c.variantComponent == comp && c.variant == name {
			return c
		}
	}
	if comp == "haproxy" {
		return haproxyBranch(name, "")
	}
	return kernelTrack(name, "", "")
}

// variantUpdates lists what the HAProxy branches and kernel tracks fix
// between two releases, by who gets it: the images that take the
// default (from the old release's default to the new one's, whatever
// variant that is) and those pinned to a variant both releases offer.
// A pinned and a default audience with the same versions are one
// record; a variant the new release no longer offers has none.
func variantUpdates(e *env, old, cur releaseVariants) ([]updateRecord, error) {
	var out []updateRecord
	for _, comp := range []string{"haproxy", "kernel"} {
		add := func(variant, from, to, audience string) error {
			if from == "" || to == "" || from == to {
				return nil
			}
			for i := range out {
				u := &out[i]
				if u.Component == comp && u.Variant == variant && u.From == from && u.To == to {
					u.Audience = append(u.Audience, audience)
					return nil
				}
			}
			c := variantComponent(comp, variant)
			u := updateRecord{Name: c.name, Title: c.title, Target: "node", Component: comp, Variant: variant,
				Audience: []string{audience}, From: from, To: to}
			res := &bumpResult{}
			if err := fixedBetweenFn(e, c, from, to, res); err != nil {
				return fmt.Errorf("%s %s -> %s: %w", c.name, from, to, err)
			}
			u.Fixes, u.Skipped, u.NotApplicable, u.FixedBugs = res.Fixed, res.Skipped, res.NotApplicable, res.FixedBugs
			out = append(out, u)
			return nil
		}
		d := cur.defaultOf(comp)
		if err := add(d.name, old.defaultOf(comp).version, d.version, "default"); err != nil {
			return nil, err
		}
		for _, v := range cur[comp] {
			if ov, ok := old.lookup(comp, v.name); ok {
				if err := add(v.name, ov.version, v.version, "pinned"); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

// fixedBetweenFn is fixedBetween, replaced in tests.
var fixedBetweenFn = fixedBetween

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
