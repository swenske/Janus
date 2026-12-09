// Command generate writes the AI assistant's HAProxy corpora (make
// ai-knowledge): the configuration and management manuals of each
// branch of variants.mk at its versions.mk pin, downloaded from
// haproxy.org and checked against the pinned sha256. A branch whose
// corpus already has its pin isn't downloaded again (-force does).
//
//	go run ./dashboard/backend/internal/ai/knowledge/generate [-root .] [-force]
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
	flag.Parse()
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
		docs, license, err := fetch(p)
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

// fetch downloads a pinned tarball, checks it, and returns its two
// manuals and its LICENSE.
func fetch(p knowledge.Pin) (map[string][]byte, []byte, error) {
	u := fmt.Sprintf("https://www.haproxy.org/download/%s/src/haproxy-%s.tar.gz", p.Branch, p.Version)
	cl := &http.Client{Timeout: 5 * time.Minute}
	resp, err := cl.Get(u)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("%s: %s", u, resp.Status)
	}
	tgz, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(tgz)
	if got := hex.EncodeToString(sum[:]); got != p.SHA256 {
		return nil, nil, fmt.Errorf("%s: sha256 %s, versions.mk pins %s", u, got, p.SHA256)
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
