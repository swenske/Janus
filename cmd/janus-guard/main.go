// janus-guard is the security extension's daemon (docs/guide/security-extension.md):
// the one process of the module that reads what the outside sends. It
// fetches the lists the policy names, reads them into addresses, and
// answers janusd over a Unix socket - janusd alone writes the node's
// rules. It runs in a SELinux domain of its own, supervised by janusd
// (internal/extensions), and keeps nothing: after a restart it fetches
// its lists again.
//
// It also hears what the applications behind the node log, when the
// policy names some (internal/security/hear): syslog over UDP and TCP,
// of which it keeps who was refused a sign-in, never the lines.
//
// janusd writes the policy in the daemon's directory (policy.json) and
// asks it to read it again (POST /v1/reload, or SIGHUP).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/swenske/Janus/internal/security"
	"github.com/swenske/Janus/internal/security/feed"
	"github.com/swenske/Janus/internal/security/hear"
)

// version is set by the build (-ldflags -X main.version=...).
var version = "dev"

func main() {
	dir := flag.String("dir", security.RunDir, "the daemon's directory: janusd's copy of the policy ("+security.PolicyFile+") and the socket ("+security.SocketFile+")")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	log.SetFlags(0)
	log.SetPrefix("security: ")

	runner := feed.NewRunner("janus-guard/" + version + " (+https://janus.sw-servers.net)")
	ear := hear.New()
	policy := filepath.Join(*dir, security.PolicyFile)
	load := func() error {
		doc, err := os.ReadFile(policy)
		if err != nil {
			return err
		}
		p, err := security.Load(doc)
		if err != nil {
			return fmt.Errorf("%s: %v", policy, err)
		}
		runner.SetPolicy(doc, p)
		ear.SetPolicy(p)
		return nil
	}
	if err := load(); err != nil {
		log.Fatalf("%v", err)
	}

	sock := filepath.Join(*dir, security.SocketFile)
	// A socket left by a daemon that didn't stop cleanly.
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Fatalf("%v", err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		log.Fatalf("%v", err)
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		log.Fatalf("%v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		st := runner.Status(version)
		st.Syslog = ear.Status()
		answer(w, st)
	})
	// The lines matched after one, answered as soon as there is one:
	// janusd waits here.
	mux.HandleFunc("GET /v1/syslog", func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		if err != nil {
			http.Error(w, "after: the last match read", http.StatusBadRequest)
			return
		}
		wait, _ := time.ParseDuration(r.URL.Query().Get("wait"))
		answer(w, ear.Matches(r.Context(), after, wait))
	})
	mux.HandleFunc("GET /v1/lists/{name}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := runner.Prefixes(r.PathValue("name"))
		if !ok {
			http.Error(w, "no such list, or nothing fetched yet", http.StatusNotFound)
			return
		}
		answer(w, p)
	})
	// A pushed list, as its host serves it - or why it couldn't be fetched.
	mux.HandleFunc("PUT /v1/lists/{name}", func(w http.ResponseWriter, r *http.Request) {
		l, err := runner.Put(r.PathValue("name"), r.URL.Query().Get("from"), http.MaxBytesReader(w, r.Body, feed.MaxBody))
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		answer(w, l)
	})
	mux.HandleFunc("POST /v1/lists/{name}/failure", func(w http.ResponseWriter, r *http.Request) {
		why, err := io.ReadAll(io.LimitReader(r.Body, 1<<10))
		if err == nil {
			err = runner.PutFailure(r.PathValue("name"), r.URL.Query().Get("from"), string(why))
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		answer(w, struct{}{})
	})
	mux.HandleFunc("GET /v1/contains", func(w http.ResponseWriter, r *http.Request) {
		addr, err := netip.ParseAddr(r.URL.Query().Get("address"))
		if err != nil {
			http.Error(w, "not an address", http.StatusBadRequest)
			return
		}
		answer(w, security.GuardContains{Lists: runner.Contains(addr)})
	})
	mux.HandleFunc("POST /v1/reload", func(w http.ResponseWriter, _ *http.Request) {
		if err := load(); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		answer(w, struct{}{})
	})
	mux.HandleFunc("POST /v1/refresh", func(w http.ResponseWriter, r *http.Request) {
		if !runner.Refresh(r.URL.Query().Get("name")) {
			http.Error(w, "no such list", http.StatusNotFound)
			return
		}
		answer(w, struct{}{})
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			if err := load(); err != nil {
				log.Printf("%v - the policy read before stays", err)
			}
		}
	}()
	go runner.Run(ctx)
	go ear.Run(ctx)
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	log.Printf("janus-guard %s answers janusd on %s", version, sock)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("%v", err)
	}
	_ = os.Remove(sock)
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("answering janusd: %v", err)
	}
}
