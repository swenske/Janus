package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// docker is the few Docker Engine API calls the updater makes itself -
// reading containers, never changing them: every change to the
// Controller goes through Docker Compose (platform.go), exactly what an
// operator would run. The one change it makes itself is removing the
// older images of the Controller's repository once an update succeeded.
type docker struct {
	hc *http.Client
}

func newDocker(socket string) *docker {
	return &docker{hc: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
}

type mount struct {
	Type        string `json:"Type"`
	Name        string `json:"Name"`
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
}

type containerInfo struct {
	ID   string `json:"Id"`
	Name string `json:"Name"`
	// Image is the ID of the image the container was created from.
	Image  string `json:"Image"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Running    bool   `json:"Running"`
		Restarting bool   `json:"Restarting"`
		StartedAt  string `json:"StartedAt"`
	} `json:"State"`
	Mounts []mount `json:"Mounts"`
}

func (d *docker) get(ctx context.Context, path string, out any) error {
	return d.do(ctx, http.MethodGet, path, out)
}

// do calls the Engine API; out, when not nil, gets the JSON answer.
func (d *docker) do(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	resp, err := d.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &apiError{Code: resp.StatusCode, msg: fmt.Sprintf("docker %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(data)))}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (d *docker) inspect(ctx context.Context, id string) (*containerInfo, error) {
	var c containerInfo
	if err := d.get(ctx, "/containers/"+url.PathEscape(id)+"/json", &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// imageUser is the user an image's processes run as - its USER
// instruction ("65532:65532"), empty when they run as root. The image
// was pulled already.
func (d *docker) imageUser(ctx context.Context, ref string) (string, error) {
	var img struct {
		Config struct {
			User string `json:"User"`
		} `json:"Config"`
	}
	if err := d.get(ctx, "/images/"+url.PathEscape(ref)+"/json", &img); err != nil {
		return "", err
	}
	return img.Config.User, nil
}

// byLabels lists the containers (running or not) carrying every label.
func (d *docker) byLabels(ctx context.Context, labels ...string) ([]string, error) {
	filters, err := json.Marshal(map[string][]string{"label": labels})
	if err != nil {
		return nil, err
	}
	var list []struct {
		ID string `json:"Id"`
	}
	if err := d.get(ctx, "/containers/json?all=1&filters="+url.QueryEscape(string(filters)), &list); err != nil {
		return nil, err
	}
	ids := make([]string, len(list))
	for i, c := range list {
		ids[i] = c.ID
	}
	return ids, nil
}

// repoImage is an image of the Controller's repository on the host.
type repoImage struct {
	ID string
	// Refs are the references naming it in the repository (repo:tag,
	// repo@sha256:...) - never another repository's.
	Refs []string
	Size int64
	// InUse: a container, running or not, was created from it.
	InUse bool
}

// repoImages lists the images with a reference in repository.
func (d *docker) repoImages(ctx context.Context, repository string) ([]repoImage, error) {
	var images []struct {
		ID          string   `json:"Id"`
		RepoTags    []string `json:"RepoTags"`
		RepoDigests []string `json:"RepoDigests"`
		Size        int64    `json:"Size"`
	}
	if err := d.get(ctx, "/images/json", &images); err != nil {
		return nil, err
	}
	var containers []struct {
		ImageID string `json:"ImageID"`
	}
	if err := d.get(ctx, "/containers/json?all=1", &containers); err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, c := range containers {
		used[c.ImageID] = true
	}
	var out []repoImage
	for _, img := range images {
		var refs []string
		for _, ref := range append(append([]string(nil), img.RepoTags...), img.RepoDigests...) {
			if refRepository(ref) == refRepository(repository) {
				refs = append(refs, ref)
			}
		}
		if len(refs) > 0 {
			out = append(out, repoImage{ID: img.ID, Refs: refs, Size: img.Size, InUse: used[img.ID]})
		}
	}
	return out, nil
}

// removeReference removes one reference to an image; the image goes
// with its last one. By reference, never by ID: an image also named in
// another repository keeps that name. A reference already gone isn't an
// error: Docker removes an image's digests with its last tag.
func (d *docker) removeReference(ctx context.Context, ref string) error {
	err := d.do(ctx, http.MethodDelete, "/images/"+url.PathEscape(ref), nil)
	var api *apiError
	if errors.As(err, &api) && api.Code == http.StatusNotFound {
		return nil
	}
	return err
}

// apiError is an Engine API answer other than 200.
type apiError struct {
	Code int
	msg  string
}

func (e *apiError) Error() string { return e.msg }

// refRepository is the repository a reference names, as Docker Hub's
// short form: "docker.io/library/x:1@sha256:..." -> "x". "" for
// "<none>" (an image with no name).
func refRepository(ref string) string {
	if strings.HasPrefix(ref, "<none>") {
		return ""
	}
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	ref = strings.TrimPrefix(ref, "docker.io/")
	ref = strings.TrimPrefix(ref, "index.docker.io/")
	return strings.TrimPrefix(ref, "library/")
}

var containerIDRE = regexp.MustCompile(`/containers/([0-9a-f]{64})/`)

// ownContainerID finds the container this process runs in: Docker
// bind-mounts /etc/hostname, /etc/hosts and /etc/resolv.conf from
// /var/lib/docker/containers/<id>/, which shows in mountinfo. The
// hostname (a container ID prefix unless compose sets hostname:) is the
// fallback.
func ownContainerID() string {
	if data, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		if m := containerIDRE.FindSubmatch(data); m != nil {
			return string(m[1])
		}
	}
	h, _ := os.Hostname()
	return h
}

// mountAt returns c's mount at destination, if any.
func (c *containerInfo) mountAt(destination string) (mount, bool) {
	for _, m := range c.Mounts {
		if m.Destination == destination {
			return m, true
		}
	}
	return mount{}, false
}

// same reports whether two mounts share their source: the same volume, or
// the same host path.
func (m mount) same(o mount) bool {
	if m.Type != o.Type {
		return false
	}
	if m.Type == "volume" {
		return m.Name != "" && m.Name == o.Name
	}
	return m.Source != "" && m.Source == o.Source
}

func (m mount) String() string {
	if m.Type == "volume" {
		return "volume " + m.Name
	}
	return m.Source
}
