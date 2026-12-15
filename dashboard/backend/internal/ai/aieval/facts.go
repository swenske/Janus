package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// gather reads what changes from one preview to the next, as the
// Controller's own pages read it: each node's ID, Janus and HAProxy
// versions; the newest Janus release on GitHub (GITHUB_TOKEN if set).
func gather(c *client) (map[string]string, error) {
	facts := map[string]string{}
	var nodes []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := c.do("GET", "/api/nodes", nil, &nodes); err != nil {
		return nil, err
	}
	for _, n := range nodes {
		facts["id:"+n.Name] = n.ID
		var info struct {
			Version    string `json:"version"`
			ActiveSlot string `json:"active_slot"`
		}
		if err := c.do("GET", "/nodes/"+n.ID+"/api/info", nil, &info); err != nil {
			return nil, fmt.Errorf("%s: %w", n.Name, err)
		}
		facts["version:"+n.Name] = info.Version
		facts["slot:"+n.Name] = info.ActiveSlot
		var hap struct {
			Version string `json:"version"`
		}
		if err := c.do("GET", "/nodes/"+n.ID+"/api/haproxy/info", nil, &hap); err != nil {
			return nil, fmt.Errorf("%s: %w", n.Name, err)
		}
		// "3.4.9-ab5581f": the release, as an answer names it.
		v, _, _ := strings.Cut(hap.Version, "-")
		facts["haproxy:"+n.Name] = v
	}
	if v, err := latestRelease(); err == nil {
		facts["latest_release"] = v
	} else {
		facts["latest_release"] = "unknown: " + err.Error()
	}
	return facts, nil
}

func latestRelease() (string, error) {
	req, err := http.NewRequest("GET", "https://api.github.com/repos/swenske/Janus/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if t := os.Getenv("GITHUB_TOKEN"); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("GitHub: %s", resp.Status)
	}
	var r struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", err
	}
	return r.TagName, nil
}
