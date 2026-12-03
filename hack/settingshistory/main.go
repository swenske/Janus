// Command settingshistory writes internal/settingscompat/history.json:
// for each proto settings document a node keeps on STATE, the releases
// that knew each of its keys - read from every release tag's protos
// (git archive + buf build), from the first release to the newest one
// before image.json said its settings itself (#771). Run once, then the
// file is frozen: a release that says its settings needs no history.
//
// Usage (needs git, buf and the release tags):
//
//	go run ./hack/settingshistory [-until vYYYY.MM.DD[-N]] > internal/settingscompat/history.json
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/swenske/Janus/internal/calver"
	"github.com/swenske/Janus/internal/settingscompat"
)

// documents are the proto settings documents, by the message they hold.
var documents = map[string]protoreflect.FullName{
	"network":     "janus.v1alpha1.NetworkConfig",
	"letsencrypt": "janus.v1alpha1.ACMEConfig",
	"acme-path":   "janus.v1alpha1.ACMEPath",
}

// lenientSince is, by document, the first release that read it leaving
// out what it didn't know (the network configuration: none before the
// releases that say their settings).
var lenientSince = map[string]string{
	"letsencrypt": "v2026.10.23-2", // #249
	"acme-path":   "v2026.10.23-2", // came with it
}

func main() {
	until := flag.String("until", "", "the newest release to read (default: the newest tag)")
	flag.Parse()
	log.SetFlags(0)

	out, err := exec.Command("git", "tag", "-l", "v*").Output()
	if err != nil {
		log.Fatalf("git tag: %v", err)
	}
	var tags []string
	for _, t := range strings.Fields(string(out)) {
		if !calver.IsRelease(t) {
			continue
		}
		if c, _ := calver.Compare(t, *until); *until != "" && c > 0 {
			continue
		}
		tags = append(tags, t)
	}
	slices.SortFunc(tags, func(a, b string) int { c, _ := calver.Compare(a, b); return c })
	if len(tags) == 0 {
		log.Fatal("no release tag")
	}

	h := settingscompat.History{Releases: tags, Documents: map[string]map[string]settingscompat.Span{}, LenientSince: lenientSince}
	last := map[string]map[string]string{} // doc -> key -> the last release that had it
	for _, tag := range tags {
		files, err := descriptors(tag)
		if err != nil {
			log.Fatalf("%s: %v", tag, err)
		}
		for doc, name := range documents {
			d, err := files.FindDescriptorByName(name)
			if errors.Is(err, protoregistry.NotFound) {
				continue // not yet
			}
			if err != nil {
				log.Fatalf("%s: %s: %v", tag, name, err)
			}
			if h.Documents[doc] == nil {
				h.Documents[doc], last[doc] = map[string]settingscompat.Span{}, map[string]string{}
			}
			for _, key := range settingscompat.ProtoKeys(d.(protoreflect.MessageDescriptor)) {
				span, seen := h.Documents[doc][key]
				switch {
				case !seen:
					span.Since = tag
				case last[doc][key] != prev(tags, tag):
					log.Fatalf("%s: %s came back in %s after %s: a span can't say it", doc, key, tag, last[doc][key])
				}
				h.Documents[doc][key] = span
				last[doc][key] = tag
			}
		}
	}
	newest := tags[len(tags)-1]
	for doc, keys := range h.Documents {
		for key, span := range keys {
			if l := last[doc][key]; l != newest {
				span.Until = l
				keys[key] = span
			}
		}
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	os.Stdout.Write(append(data, '\n'))
}

// prev is the release before tag.
func prev(tags []string, tag string) string {
	i := slices.Index(tags, tag)
	if i <= 0 {
		return ""
	}
	return tags[i-1]
}

// descriptors builds tag's protos.
func descriptors(tag string) (*protoregistry.Files, error) {
	dir, err := os.MkdirTemp("", "settingshistory-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	archive := exec.Command("git", "archive", tag, "api/proto", "buf.yaml")
	var tarball bytes.Buffer
	archive.Stdout, archive.Stderr = &tarball, os.Stderr
	if err := archive.Run(); err != nil {
		return nil, fmt.Errorf("git archive: %w", err)
	}
	untar := exec.Command("tar", "-x", "-C", dir)
	untar.Stdin, untar.Stderr = &tarball, os.Stderr
	if err := untar.Run(); err != nil {
		return nil, fmt.Errorf("tar: %w", err)
	}
	set := filepath.Join(dir, "set.binpb")
	build := exec.Command("buf", "build", "-o", set)
	build.Dir, build.Stderr = dir, os.Stderr
	if err := build.Run(); err != nil {
		return nil, fmt.Errorf("buf build: %w", err)
	}
	data, err := os.ReadFile(set)
	if err != nil {
		return nil, err
	}
	var fds descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(data, &fds); err != nil {
		return nil, err
	}
	return protodesc.NewFiles(&fds)
}
