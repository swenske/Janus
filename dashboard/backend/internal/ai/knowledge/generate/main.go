// Command generate writes the AI assistant's HAProxy corpora (make
// ai-knowledge): the configuration and management manuals of each
// branch of variants.mk at its versions.mk pin, downloaded from
// haproxy.org and checked against the pinned sha256. A branch whose
// corpus already has its pin isn't downloaded again (-force does), nor is
// a tarball hack/upstream has just downloaded to check it (-cache, its
// UPSTREAM_CACHE): haproxy.org answers 429 to whoever asks twice in a row.
//
//	go run ./dashboard/backend/internal/ai/knowledge/generate [-root .] [-cache DIR] [-force]
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
)

func main() {
	root := flag.String("root", ".", "the repository")
	force := flag.Bool("force", false, "download and cut every branch again, even one already at its pin")
	cache := flag.String("cache", "", "where hack/upstream keeps its downloads (default $UPSTREAM_CACHE, else build/upstream-cache)")
	flag.Parse()
	if *cache == "" {
		if *cache = os.Getenv("UPSTREAM_CACHE"); *cache == "" {
			*cache = filepath.Join(*root, "build", "upstream-cache")
		}
	}
	out := filepath.Join(*root, "dashboard/backend/internal/ai/knowledge/data")

	pins, err := knowledge.HAProxyPins(*root)
	if err != nil {
		log.Fatal(err)
	}
	for _, p := range pins {
		file := filepath.Join(out, "haproxy-"+p.Branch+".json.gz")
		if old, err := os.ReadFile(file); err == nil && !*force {
			if oc, err := knowledge.Decode(old); err == nil && oc.Version == p.Version && oc.TarballSHA256 == p.SHA256 {
				log.Printf("haproxy %s: %s already", p.Branch, p.Version)
				continue
			}
		}
		docs, license, err := fetch(p, *cache)
		if err != nil {
			log.Fatal(err)
		}
		c := knowledge.HAProxyDocs(p.Branch, p.Version, p.SHA256, docs)
		var b bytes.Buffer
		if err := knowledge.EncodeGzip(&b, c); err != nil {
			log.Fatal(err)
		}
		write(file, b.Bytes())
		write(filepath.Join(out, "HAPROXY-LICENSE.txt"), license)
		log.Printf("haproxy %s: %s, %d sections", p.Branch, p.Version, len(c.Chunks))
	}
}

func write(path string, b []byte) {
	if err := os.WriteFile(path, b, 0o644); err != nil {
		log.Fatal(err)
	}
}

var docFile = regexp.MustCompile(`^haproxy-[^/]+/doc/(configuration|management)\.txt$`)

// cached returns the tarball with the pinned sha256 among hack/upstream's
// downloads (<hash of the URL>-haproxy-<version>.tar.gz), nil without one.
func cached(p knowledge.Pin, dir string) []byte {
	files, _ := filepath.Glob(filepath.Join(dir, "*haproxy-"+p.Version+".tar.gz"))
	for _, file := range files {
		if tgz, err := os.ReadFile(file); err == nil && sha256Hex(tgz) == p.SHA256 {
			return tgz
		}
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// busyWaits: how long before asking again a server that answered 429 or
// failed. A variable: the test doesn't wait.
var busyWaits = []time.Duration{10 * time.Second, 30 * time.Second, 60 * time.Second}

func download(u string) ([]byte, error) {
	cl := &http.Client{Timeout: 5 * time.Minute}
	for try := 0; ; try++ {
		resp, err := cl.Get(u)
		if err == nil && resp.StatusCode == http.StatusOK {
			defer resp.Body.Close()
			return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		}
		again := true
		if err == nil {
			resp.Body.Close()
			err = fmt.Errorf("%s: %s", u, resp.Status)
			again = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		}
		if !again || try == len(busyWaits) {
			return nil, err
		}
		log.Printf("%v - trying again in %s", err, busyWaits[try])
		time.Sleep(busyWaits[try])
	}
}

// fetch returns a pinned tarball's two manuals and its LICENSE, from
// hack/upstream's downloads or from haproxy.org, checked.
func fetch(p knowledge.Pin, cache string) (map[string][]byte, []byte, error) {
	u := fmt.Sprintf("https://www.haproxy.org/download/%s/src/haproxy-%s.tar.gz", p.Branch, p.Version)
	tgz := cached(p, cache)
	if tgz == nil {
		var err error
		if tgz, err = download(u); err != nil {
			return nil, nil, err
		}
		if got := sha256Hex(tgz); got != p.SHA256 {
			return nil, nil, fmt.Errorf("%s: sha256 %s, versions.mk pins %s", u, got, p.SHA256)
		}
	}
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, nil, err
	}
	tr := tar.NewReader(zr)
	docs := map[string][]byte{}
	var license []byte
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if m := docFile.FindStringSubmatch(h.Name); m != nil {
			if docs[m[1]], err = io.ReadAll(tr); err != nil {
				return nil, nil, err
			}
		} else if strings.Count(h.Name, "/") == 1 && strings.HasSuffix(h.Name, "/LICENSE") {
			if license, err = io.ReadAll(tr); err != nil {
				return nil, nil, err
			}
		}
	}
	if len(docs) != 2 || license == nil {
		return nil, nil, fmt.Errorf("%s: no doc/configuration.txt, doc/management.txt or LICENSE", u)
	}
	return docs, license, nil
}
