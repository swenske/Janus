// Command extpack packs optional extensions for the image build (see
// docs/image-factory.md):
//
//	extpack pack -name NAME -arch ARCH -version VERSION -tree DIR -out FILE.tar
//	extpack catalog -release VERSION -out FILE.json NAME=VERSION...
//
// pack turns an extension's exported file tree (extensions/<name>/
// Dockerfile's export stage) into the tar rootfs/assemble.sh layers onto
// the base rootfs: the tree, the extension's manifest at
// usr/lib/janus/extensions/<name>.json (with its version filled in), and
// a .janus-labels file listing the SELinux types to set on its files.
//
// catalog writes schematic-catalog.json: the extensions a release can
// build a schematic with.
//
//	extpack id [-schematic FILE]
//	extpack layers -schematic FILE -arch ARCH -dir DIR [-catalog FILE]
//
// id prints a schematic's ID (the default schematic's without -schematic);
// layers prints the extension tars (in DIR) a schematic needs for ARCH,
// checking each exists and is built for ARCH, and that the schematic
// names every extension one of them requires (no extension is layered
// alone) - with -catalog, the HAProxy layer of the branch the schematic
// gets first (a release's inputs).
//
//	extpack inputs -schematic FILE -catalog FILE -arch ARCH [-only base|haproxy|kernel|extensions]
//
// inputs prints the release assets an image of the schematic is built
// from, one per line: what the image factory downloads.
//
//	extpack check -schematic FILE -catalog FILE -arch ARCH [-id ID]
//
// check verifies a schematic against a release's catalog - and, with
// -id, that it is the schematic with that ID.
//
//	extpack variant [-schematic FILE] [-arch ARCH] haproxy|kernel
//
// variant prints the HAProxy branch or kernel track a schematic gets
// (variants.mk, in the current directory): the Makefile builds with it.
//
//	extpack image-info [-schematic FILE] [-catalog FILE] -arch ARCH [-version V] -out FILE
//
// image-info writes the image.json of an image of the schematic
// (schematic.ImageInfoPath): the variants it gets from the release's
// catalog, or from variants.mk without -catalog.
package main

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/swenske/Janus/internal/extensions"
	"github.com/swenske/Janus/internal/schematic"
	"github.com/swenske/Janus/internal/settingscompat/stored"
	"github.com/swenske/Janus/internal/variants"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		log.Fatal("usage: extpack pack|catalog|weigh ...")
	}
	switch os.Args[1] {
	case "pack":
		pack(os.Args[2:])
	case "catalog":
		catalog(os.Args[2:])
	case "id":
		schematicID(os.Args[2:])
	case "layers":
		layers(os.Args[2:])
	case "check":
		check(os.Args[2:])
	case "variant":
		variant(os.Args[2:])
	case "image-info":
		imageInfo(os.Args[2:])
	case "inputs":
		inputs(os.Args[2:])
	case "weigh":
		weigh(os.Args[2:])
	default:
		log.Fatalf("unknown command %q", os.Args[1])
	}
}

func readManifest(name string) *extensions.Manifest {
	m, err := readManifestIn("extensions", name)
	if err != nil {
		log.Fatal(err)
	}
	return m
}

// readManifestIn reads dir/<name>/manifest.json, strictly.
func readManifestIn(dir, name string) (*extensions.Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, name, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m extensions.Manifest
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("extensions/%s/manifest.json: %w", name, err)
	}
	if m.Name != name {
		return nil, fmt.Errorf("extensions/%s/manifest.json names itself %q", name, m.Name)
	}
	return &m, nil
}

// entry is m's catalog entry.
func entry(m *extensions.Manifest) schematic.CatalogEntry {
	return schematic.CatalogEntry{Name: m.Name, Version: m.Version, Description: m.Description, Arches: m.Arches,
		Homepage: m.Homepage, Replaces: m.Replaces, Requires: m.Requires}
}

// treeCatalog is the catalog of every extension dir holds
// (extensions/*/manifest.json): what layers checks a schematic's
// requirements against, as the image factory checks them against a
// release's.
func treeCatalog(dir string) (*schematic.Catalog, error) {
	dirs, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	c := &schematic.Catalog{}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		m, err := readManifestIn(dir, d.Name())
		if err != nil {
			return nil, err
		}
		c.Extensions = append(c.Extensions, entry(m))
	}
	return c, nil
}

// catalogRequirements refuses a catalog with an extension requiring one
// the catalog doesn't carry, by its name: the release would offer an
// extension no schematic can have.
func catalogRequirements(c *schematic.Catalog) error {
	for _, e := range c.Extensions {
		for _, req := range e.Requires {
			if _, ok := c.Lookup(req); !ok {
				return fmt.Errorf("extension %s requires %s, which the catalog doesn't carry", e.Name, req)
			}
		}
	}
	return nil
}

func pack(args []string) {
	fl := flag.NewFlagSet("pack", flag.ExitOnError)
	name := fl.String("name", "", "extension name")
	arch := fl.String("arch", "", "architecture")
	version := fl.String("version", "", "extension version")
	tree := fl.String("tree", "", "exported file tree")
	out := fl.String("out", "", "output tar")
	_ = fl.Parse(args)
	if *name == "" || *arch == "" || *version == "" || *tree == "" || *out == "" {
		fl.Usage()
		os.Exit(2)
	}
	m := readManifest(*name)
	m.Version = *version
	if err := m.Validate(); err != nil {
		log.Fatal(err)
	}
	if !slices.Contains(m.Arches, *arch) {
		log.Fatalf("%s isn't built for %s (arches: %v)", *name, *arch, m.Arches)
	}
	for p := range m.Labels {
		if _, err := os.Stat(filepath.Join(*tree, p)); err != nil {
			log.Fatalf("%s labels %s, which the tree doesn't have: %v", *name, p, err)
		}
	}
	for _, s := range m.Services {
		if _, err := os.Stat(filepath.Join(*tree, s.Path)); err != nil {
			log.Fatalf("service %s runs %s, which the tree doesn't have: %v", s.ID, s.Path, err)
		}
	}

	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	tw := tar.NewWriter(f)
	if err := addTree(tw, *tree); err != nil {
		log.Fatal(err)
	}
	manifest, _ := json.MarshalIndent(m, "", "  ")
	if err := addFile(tw, "usr/lib/janus/extensions/"+m.Name+".json", append(manifest, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
	var labels strings.Builder
	paths := make([]string, 0, len(m.Labels))
	for p := range m.Labels {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		fmt.Fprintf(&labels, "%s %s\n", p, m.Labels[p])
	}
	if err := addFile(tw, ".janus-labels", []byte(labels.String()), 0o644); err != nil {
		log.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("packed %s %s (%s) into %s\n", m.Name, m.Version, *arch, *out)
}

var epoch = time.Unix(0, 0)

// addTree adds dir's content, sorted, owned by root, with a fixed mtime,
// so the same tree always gives the same tar.
func addTree(tw *tar.Writer, dir string) error {
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(paths)
	for _, p := range paths {
		rel, _ := filepath.Rel(dir, p)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if rel == ".janus-labels" || strings.HasPrefix(rel, "usr/lib/janus/extensions/") {
			return fmt.Errorf("%s is reserved for extpack", rel)
		}
		switch {
		case info.IsDir():
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: rel + "/", Mode: int64(info.Mode().Perm()), ModTime: epoch}); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if err := addFile(tw, rel, data, info.Mode().Perm()); err != nil {
				return err
			}
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: rel, Linkname: target, Mode: 0o777, ModTime: epoch}); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s: unsupported file type %s", rel, info.Mode().Type())
		}
	}
	return nil
}

func addFile(tw *tar.Writer, name string, data []byte, mode fs.FileMode) error {
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: int64(mode), Size: int64(len(data)), ModTime: epoch}); err != nil {
		return err
	}
	_, err := io.Copy(tw, strings.NewReader(string(data)))
	return err
}

func catalog(args []string) {
	fl := flag.NewFlagSet("catalog", flag.ExitOnError)
	release := fl.String("release", "", "Janus release")
	out := fl.String("out", "", "output file")
	_ = fl.Parse(args)
	if *release == "" || *out == "" {
		fl.Usage()
		os.Exit(2)
	}
	// Everything variants.mk says - the branches, the tracks, the console
	// choices, what's retired - as CatalogVariants gives it: a new kind of
	// choice reaches the catalog without a line here (v2026.10.20-3's
	// catalog had no console choices: this copied three fields by hand).
	set, err := variants.Load(".")
	if err != nil {
		log.Fatal(err)
	}
	c := set.CatalogVariants()
	c.Version, c.Extensions = *release, []schematic.CatalogEntry{}
	for _, arg := range fl.Args() {
		name, version, ok := strings.Cut(arg, "=")
		if !ok || version == "" {
			log.Fatalf("%q: want NAME=VERSION", arg)
		}
		m := readManifest(name)
		m.Version = version
		if err := m.Validate(); err != nil {
			log.Fatal(err)
		}
		c.Extensions = append(c.Extensions, entry(m))
	}
	if len(c.Extensions) == 0 {
		log.Fatal(errors.New("no extension given"))
	}
	if err := catalogRequirements(c); err != nil {
		log.Fatal(err)
	}
	// arm64 only serves the Raspberry Pi images: while they're suspended
	// (variants.mk) the release publishes no arm64 input, and its catalog
	// says so - the factory refuses an arm64 build with the catalog's
	// message instead of a missing download.
	if slices.Contains(set.Suspended, variants.TargetRaspberryPi) {
		dropArch(c, "arm64")
	}
	slices.SortFunc(c.Extensions, func(a, b schematic.CatalogEntry) int { return strings.Compare(a.Name, b.Name) })
	data, _ := json.MarshalIndent(c, "", "  ")
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("wrote %s (%d extensions, %d HAProxy branches, %d kernel tracks, console %v, CPU mitigations %v)\n", *out, len(c.Extensions), len(c.HAProxy), len(c.Kernel), c.Console, c.CPUMitigations)
}

// dropArch takes arch off everything c offers.
func dropArch(c *schematic.Catalog, arch string) {
	drop := func(arches []string) []string {
		return slices.DeleteFunc(slices.Clone(arches), func(a string) bool { return a == arch })
	}
	for i := range c.HAProxy {
		c.HAProxy[i].Arches = drop(c.HAProxy[i].Arches)
	}
	for i := range c.Kernel {
		c.Kernel[i].Arches = drop(c.Kernel[i].Arches)
	}
	for i := range c.Extensions {
		c.Extensions[i].Arches = drop(c.Extensions[i].Arches)
	}
}

func loadSchematic(file string) *schematic.Schematic {
	if file == "" {
		return schematic.Default()
	}
	data, err := os.ReadFile(file)
	if err != nil {
		log.Fatal(err)
	}
	sc, err := schematic.Parse(data)
	if err != nil {
		log.Fatalf("%s: %v", file, err)
	}
	return sc
}

func schematicID(args []string) {
	fl := flag.NewFlagSet("id", flag.ExitOnError)
	file := fl.String("schematic", "", "schematic JSON (default: the default schematic)")
	_ = fl.Parse(args)
	fmt.Println(loadSchematic(*file).ID())
}

func layers(args []string) {
	fl := flag.NewFlagSet("layers", flag.ExitOnError)
	file := fl.String("schematic", "", "schematic JSON")
	arch := fl.String("arch", "", "architecture")
	dir := fl.String("dir", "", "directory holding extension-<name>-<arch>.tar")
	catalogFile := fl.String("catalog", "", "the release's schematic-catalog.json: lay its HAProxy first")
	_ = fl.Parse(args)
	if *arch == "" || *dir == "" {
		fl.Usage()
		os.Exit(2)
	}
	sc := loadSchematic(*file)
	// An extension layered without one it requires: refused with the
	// image factory's message (it would start and wait forever).
	tree, err := treeCatalog("extensions")
	if err != nil {
		log.Fatal(err)
	}
	if err := tree.CheckRequirements(sc.Extensions()); err != nil {
		log.Fatal(err)
	}
	var out []string
	if *catalogFile != "" {
		name := releaseInputs(sc, loadCatalog(*catalogFile), *arch).haproxy
		if name == "" {
			log.Fatalf("%s offers no HAProxy branch: its base tree carries HAProxy", *catalogFile)
		}
		tarPath := filepath.Join(*dir, name)
		if _, err := os.Stat(tarPath); err != nil {
			log.Fatalf("HAProxy: %v", err)
		}
		out = append(out, tarPath)
	}
	for _, name := range sc.Extensions() {
		m := readManifest(name)
		if !slices.Contains(m.Arches, *arch) {
			log.Fatalf("extension %s isn't available for %s (only %v)", name, *arch, m.Arches)
		}
		tarPath := filepath.Join(*dir, "extension-"+name+"-"+*arch+".tar")
		if _, err := os.Stat(tarPath); err != nil {
			log.Fatalf("extension %s: %v - build it first", name, err)
		}
		out = append(out, tarPath)
	}
	fmt.Println(strings.Join(out, " "))
}

func loadCatalog(file string) *schematic.Catalog {
	data, err := os.ReadFile(file)
	if err != nil {
		log.Fatal(err)
	}
	c, err := schematic.ParseCatalog(data)
	if err != nil {
		log.Fatal(err)
	}
	return c
}

// inputSet names the release assets an image is built from.
type inputSet struct {
	base, haproxy, kernel string
	extensions            []string
}

// releaseInputs is what an image of sc for arch is built from, by the
// names a release publishes them under: the kernel of its track
// (kernel-<track>-<arch>), the HAProxy layer of its branch. A catalog
// from before variants has one kernel-<arch> and no HAProxy layer: its
// base tree carries HAProxy.
func releaseInputs(sc *schematic.Schematic, c *schematic.Catalog, arch string) inputSet {
	r, err := c.Resolve(sc, arch)
	if err != nil {
		log.Fatal(err)
	}
	in := inputSet{base: "rootfs-base-" + arch + ".tar", kernel: "kernel-" + arch}
	if r.HAProxy.Name != "" {
		in.haproxy = "haproxy-" + r.HAProxy.Name + "-" + arch + ".tar"
	}
	if r.Kernel.Name != "" {
		in.kernel = "kernel-" + r.Kernel.Name + "-" + arch
	}
	for _, name := range sc.Extensions() {
		in.extensions = append(in.extensions, "extension-"+name+"-"+arch+".tar")
	}
	return in
}

func inputs(args []string) {
	fl := flag.NewFlagSet("inputs", flag.ExitOnError)
	file := fl.String("schematic", "", "schematic JSON")
	catalogFile := fl.String("catalog", "", "the release's schematic-catalog.json")
	arch := fl.String("arch", "", "architecture")
	only := fl.String("only", "", "only this input: base, haproxy, kernel or extensions")
	_ = fl.Parse(args)
	if *catalogFile == "" || *arch == "" {
		fl.Usage()
		os.Exit(2)
	}
	in := releaseInputs(loadSchematic(*file), loadCatalog(*catalogFile), *arch)
	var out []string
	switch *only {
	case "":
		out = append([]string{in.base, in.haproxy, in.kernel}, in.extensions...)
	case "base":
		out = []string{in.base}
	case "haproxy":
		out = []string{in.haproxy}
	case "kernel":
		out = []string{in.kernel}
	case "extensions":
		out = in.extensions
	default:
		log.Fatalf("-only %q: want base, haproxy, kernel or extensions", *only)
	}
	for _, name := range out {
		if name != "" {
			fmt.Println(name)
		}
	}
}

func check(args []string) {
	fl := flag.NewFlagSet("check", flag.ExitOnError)
	file := fl.String("schematic", "", "schematic JSON")
	catalogFile := fl.String("catalog", "", "schematic-catalog.json")
	arch := fl.String("arch", "", "architecture")
	id := fl.String("id", "", "expected schematic ID")
	_ = fl.Parse(args)
	if *catalogFile == "" || *arch == "" {
		fl.Usage()
		os.Exit(2)
	}
	sc := loadSchematic(*file)
	if *id != "" && sc.ID() != *id {
		log.Fatalf("the schematic's ID is %s, not %s", sc.ID(), *id)
	}
	c := loadCatalog(*catalogFile)
	if err := c.Check(sc, *arch); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("schematic %s: ok for %s %s\n", sc.ID(), c.Version, *arch)
}

func variant(args []string) {
	fl := flag.NewFlagSet("variant", flag.ExitOnError)
	file := fl.String("schematic", "", "schematic JSON (default: the default schematic)")
	arch := fl.String("arch", "amd64", "architecture")
	_ = fl.Parse(args)
	if fl.NArg() == 1 && fl.Arg(0) == "console" {
		// The console needs no catalog: serial or screen, the schematic's.
		fmt.Println(loadSchematic(*file).ConsoleChoice())
		return
	}
	if fl.NArg() == 1 && fl.Arg(0) == "cpu-mitigations" {
		// Nor the CPU mitigations: on or off, the schematic's.
		fmt.Println(loadSchematic(*file).MitigationsChoice())
		return
	}
	if fl.NArg() != 1 || (fl.Arg(0) != schematic.ComponentHAProxy && fl.Arg(0) != schematic.ComponentKernel) {
		log.Fatal("usage: extpack variant [-schematic FILE] [-arch ARCH] haproxy|kernel|console|cpu-mitigations")
	}
	set, err := variants.Load(".")
	if err != nil {
		log.Fatal(err)
	}
	haproxy, kernel, err := set.Resolve(loadSchematic(*file), *arch)
	if err != nil {
		log.Fatal(err)
	}
	if fl.Arg(0) == schematic.ComponentHAProxy {
		fmt.Println(haproxy.Name)
	} else {
		fmt.Println(kernel.Name)
	}
}

func imageInfo(args []string) {
	fl := flag.NewFlagSet("image-info", flag.ExitOnError)
	file := fl.String("schematic", "", "schematic JSON (default: the default schematic)")
	catalogFile := fl.String("catalog", "", "the release's schematic-catalog.json (default: variants.mk)")
	arch := fl.String("arch", "", "architecture")
	version := fl.String("version", "", "Janus release")
	out := fl.String("out", "", "output file")
	_ = fl.Parse(args)
	if *arch == "" || *out == "" {
		fl.Usage()
		os.Exit(2)
	}
	sc := loadSchematic(*file)
	var c *schematic.Catalog
	if *catalogFile != "" {
		data, err := os.ReadFile(*catalogFile)
		if err != nil {
			log.Fatal(err)
		}
		if c, err = schematic.ParseCatalog(data); err != nil {
			log.Fatal(err)
		}
	} else {
		set, err := variants.Load(".")
		if err != nil {
			log.Fatal(err)
		}
		c = set.CatalogVariants()
	}
	// Only the variants: the extensions are checked where they're layered.
	r, err := c.Resolve(&schematic.Schematic{Customization: schematic.Customization{
		HAProxy: sc.HAProxyBranch(), Kernel: sc.KernelTrack()}}, *arch)
	if err != nil {
		log.Fatal(err)
	}
	info := schematic.NewImageInfo(sc, r, *version, *arch)
	// What the kernel drives: this checkout's (a release's own, for the
	// image factory), amd64's kernels only.
	if *arch == "amd64" {
		set, err := variants.Load(".")
		if err != nil {
			log.Fatal(err)
		}
		info.Kernel.Flavor, info.Kernel.Drivers = set.KernelFlavor, set.KernelDrivers
	}
	// What its janusd reads of the settings a node keeps: this
	// checkout's, the one the image's janusd is built from.
	info.Settings = stored.Self()
	data, _ := json.MarshalIndent(info, "", "  ")
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
}
