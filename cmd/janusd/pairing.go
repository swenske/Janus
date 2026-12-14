package main

import (
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/api"
	"github.com/swenske/Janus/internal/apicompat"
	"github.com/swenske/Janus/internal/pairing"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/selfregister"
)

// pairingMarker, in -pki-dir, says the node's PKI was made by a janusd
// that pairs: a node whose admin credential (admin.crt) a first boot
// printed without it is from before the code, used that way - its own
// credential lets in there, as before, and it opens no window.
const pairingMarker = "pairing"

// markPairing marks a PKI made this boot (pairingMarker).
func markPairing(pkiDir string) {
	if err := os.WriteFile(filepath.Join(pkiDir, pairingMarker), []byte("this PKI was made by a janusd that pairs (internal/pairing)\n"), 0o600); err != nil {
		log.Printf("pairing: %v", err)
	}
}

// pairingWanted reports whether this node opens its pairing window
// (internal/pairing): it trusts no fleet, no Controller was provisioned
// - registering, or registered -, and it isn't a node from before the
// code (pairingMarker). A fleet that couldn't be read leaves it shut.
func pairingWanted(fleet *pki.Fleet, fleetErr error, pkiDir string) bool {
	if fleetErr != nil || fleet == nil || fleet.Root() != nil {
		return false
	}
	if cfg, err := selfregister.Read(selfregister.Dir); err != nil || cfg != nil {
		return false
	}
	_, admin := os.Stat(filepath.Join(pkiDir, "admin.crt"))
	_, marked := os.Stat(filepath.Join(pkiDir, pairingMarker))
	return admin != nil || marked == nil
}

// pairingListen is -pairing-addr resolved: "auto" is the default port
// on a node (-manage-host), nothing elsewhere - several janusd on one
// machine (tests, local-dev) would fight for it.
func pairingListen(flagValue string, manageHost bool) string {
	if flagValue != "auto" {
		return flagValue
	}
	if manageHost {
		return ":" + pairing.DefaultPort
	}
	return ""
}

// pairingWindow is the window open on this node.
type pairingWindow struct {
	addr   string
	window *pairing.Window
	srv    *grpc.Server
	// rescueUntil: a rescue volume's window, open until then.
	rescueUntil time.Time
	// listening is where the window answers (addr resolved).
	listening net.Addr

	mu   sync.Mutex
	code pairing.Code
	leaf tls.Certificate
}

// pairingRenewal is pairing.Renewal - a var so tests can shorten it.
var pairingRenewal = pairing.Renewal

// current is the window's certificate and code now.
func (w *pairingWindow) current() (*tls.Certificate, pairing.Code) {
	w.mu.Lock()
	defer w.mu.Unlock()
	leaf := w.leaf
	return &leaf, w.code
}

// renew gives the window a new certificate and code (pairing.Renewal):
// handshakes present the new certificate, the old code no longer opens
// the window, the console shows the new code.
func (w *pairingWindow) renew(local *pki.Local, hostname string) {
	leaf, err := pairing.NewLeaf(local.CA(), hostname, pki.LocalIPs())
	if err != nil {
		log.Printf("pairing: renewing the window's certificate: %v - the current one stays", err)
		return
	}
	code, err := pairing.NewCode(leaf.Certificate[0])
	if err != nil {
		log.Printf("pairing: renewing the code: %v - the current one stays", err)
		return
	}
	w.mu.Lock()
	w.leaf, w.code = leaf, code
	w.mu.Unlock()
	w.window.Renew(code.SecretBytes())
	log.Printf("pairing: the window on %s has a new certificate and code, its code on the console - the previous one no longer opens it", w.addr)
	w.sayCode()
}

// openPairing opens the pairing window on addr: its own certificate, its
// own server serving PairingService alone, a new code - nil when it
// can't (nothing then lets in but what did before: say so). With a
// rescueUntil, it's a rescue volume's (rescue.go): Rescue answers too,
// whatever the node trusts, until then - rescued is called once it did.
func openPairing(addr string, local *pki.Local, access *api.Access, fleet *pki.Fleet, hostname string, rescueUntil time.Time, rescued func(), onClose func(why string)) *pairingWindow {
	leaf, err := pairing.NewLeaf(local.CA(), hostname, pki.LocalIPs())
	if err != nil {
		log.Printf("pairing: the window's certificate: %v - no pairing window", err)
		return nil
	}
	code, err := pairing.NewCode(leaf.Certificate[0])
	if err != nil {
		log.Printf("pairing: the code: %v - no pairing window", err)
		return nil
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("pairing: listen on %s: %v - no pairing window", addr, err)
		return nil
	}
	rescue := !rescueUntil.IsZero()
	lifetime := time.Duration(0)
	if rescue {
		lifetime = time.Until(rescueUntil)
	}
	w := &pairingWindow{code: code, leaf: leaf, addr: addr, window: pairing.NewWindow(code.SecretBytes(), lifetime), rescueUntil: rescueUntil, listening: lis.Addr()}
	w.srv = grpc.NewServer(grpc.Creds(credentials.NewTLS(pairing.ServerTLSFrom(func() *tls.Certificate { c, _ := w.current(); return c }))), grpc.UnaryInterceptor(api.PairingInterceptor))
	apicompat.Register(w.srv, &janusv1beta1.PairingService_ServiceDesc, &api.Pairing{Window: w.window, Access: access, RescueVolume: rescue, OnRescue: rescued})
	go func() {
		if err := w.srv.Serve(lis); err != nil {
			log.Printf("pairing: %v", err)
		}
	}()
	every := pairingRenewal
	// The window closes once the node trusts a fleet - paired, given one
	// with TrustSet or by its Controller -, or after its tries: the port
	// with it. A rescue window, once it gave its certificate (or a
	// fleet), after its tries, or at its time.
	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		var end, renewal <-chan time.Time
		if rescue {
			end = time.After(lifetime)
		} else {
			// A pairing window has no end of its own: its certificate and
			// code are renewed, so the code's 59 bits never name one
			// certificate for long (security review 2026-11-05 #28).
			r := time.NewTicker(every)
			defer r.Stop()
			renewal = r.C
		}
	wait:
		for {
			select {
			case <-w.window.Done():
				break wait
			case <-end:
				w.window.Close("its time is up")
				break wait
			case <-renewal:
				w.renew(local, hostname)
			case <-tick.C:
				if !rescue && fleet.Root() != nil {
					w.window.Close("the node trusts a fleet")
					break wait
				}
			}
		}
		why := w.window.Closed()
		log.Printf("pairing: the window on %s is closed: %s", addr, why)
		if onClose != nil {
			onClose(why)
		}
		if why == "paired" || why == "rescued" {
			// The call that paired it may come again, its answer lost.
			time.Sleep(api.PairReplay)
		}
		w.srv.GracefulStop()
	}()
	if rescue {
		log.Printf("rescue: a rescue volume - a rescue window on %s until %s, its code on the console", addr, rescueUntil.Format(time.RFC3339))
	} else {
		log.Printf("pairing: the node trusts nothing yet - a pairing window on %s, its code on the console", addr)
	}
	return w
}

// sayCode shows the window's code on the console - never in janusd's log,
// which Logs, the LOGS partition and log forwarding carry.
func (w *pairingWindow) sayCode() {
	_, code := w.current()
	if !w.rescueUntil.IsZero() {
		fmt.Fprintf(os.Stderr, "rescue: code %s on %s until %s - janusctl access rescue -endpoint ADDRESS -code CODE DIR\n", code, w.addr, w.rescueUntil.Format("15:04 MST"))
		return
	}
	fmt.Fprintf(os.Stderr, "pairing: code %s on %s - janusctl fleet adopt NAME -endpoint ADDRESS -code CODE, or the Controller's Add node\n", code, w.addr)
}
