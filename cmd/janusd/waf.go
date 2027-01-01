package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/swenske/Janus/internal/extensions"
	"github.com/swenske/Janus/internal/haproxy"
	"github.com/swenske/Janus/internal/ring"
	"github.com/swenske/Janus/internal/waf"
)

// newWAF makes the waf extension's manager and loads its saved policy -
// before HAProxy starts, which asks for the files written from it. Nil
// when janusd doesn't manage a node, or the image has no such extension.
func newWAF(manageHost bool, haproxyCfg string) *waf.Manager {
	if !manageHost {
		return nil
	}
	m := waf.New()
	if !m.Available() {
		return nil
	}
	m.HAProxyDir = filepath.Dir(haproxyCfg)
	m.HAProxyConfig = func() string {
		cfg, _ := os.ReadFile(haproxyCfg)
		return string(cfg)
	}
	if err := m.Boot(); err != nil {
		log.Printf("waf: %v", err)
	}
	return m
}

// startWAF gives the manager the node's HAProxy and janusd's supervisor,
// once both exist, and has it read what the engine says it matched -
// output is the engine's, as janusd keeps it.
func startWAF(m *waf.Manager, hap *haproxy.Manager, svc *extensions.Manager, output *ring.Ring[string]) {
	if m == nil {
		return
	}
	m.ReloadHAProxy = hap.Reload
	m.ShowStat = hap.ShowStat
	m.ProcVar = hap.ProcVar
	m.Services = svc
	if output != nil {
		go m.Follow(context.Background(), output)
	}
	// HAProxy's counts start again at each of its reloads: read often,
	// little is lost across one.
	go m.Watch(context.Background(), 2*time.Second)
}
