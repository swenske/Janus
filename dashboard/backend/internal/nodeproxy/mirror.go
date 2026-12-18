// The image factory's mirror: when the factory can't be reached - no
// connection, no answer in time, a 5xx from its front end - nodes with
// extensions still get their update, from a read-only copy of the update
// bundles the factory built for its two newest releases (the site in
// mirror mode: janus-mirror.sw-servers.net for janus.sw-servers.net,
// docs/image-factory.md). Its bundles are the factory's own: the node
// checks their SHA-256 and the UKIs' signature wherever they come from.
package nodeproxy

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// DefaultImageFactory is ImageFactoryURL's default, and
// DefaultImageFactoryMirror its mirror.
const (
	DefaultImageFactory       = "https://janus.sw-servers.net"
	DefaultImageFactoryMirror = "https://janus-mirror.sw-servers.net"
)

// ImageFactoryMirrorURL is asked when the image factory can't be reached;
// empty: none. Set once at startup (dashboardd's -image-factory-mirror,
// MirrorFor).
var ImageFactoryMirrorURL = ""

// MirrorFor is the mirror dashboardd's -image-factory-mirror names for
// the image factory factory: "auto" is the default factory's own mirror
// when factory is the default one, none with another; anything else is
// taken as given ("" for none).
func MirrorFor(factory, mirror string) string {
	if mirror != "auto" {
		return strings.TrimRight(mirror, "/")
	}
	if strings.TrimRight(factory, "/") == DefaultImageFactory {
		return DefaultImageFactoryMirror
	}
	return ""
}

// factoryTryTimeout bounds each call to the factory when its mirror can
// answer instead: a network that's down otherwise holds the answer until
// the whole fetch's deadline, and the mirror never gets asked. Each call
// has its own (#916): one budget for the whole exchange - register the
// schematic, ask for its image, start its build - ran out on a factory
// slow to register a schematic after a restart, and a new image that
// only the factory could build was looked for on the mirror.
var factoryTryTimeout = 10 * time.Second

// tryBudget carries factoryTryTimeout to factoryCallAs, in withMirror's
// calls to the factory.
type tryBudget struct{}

// unreachableError is an image factory failure that isn't its answer: no
// connection, a timeout, a 5xx.
type unreachableError struct{ err error }

func (e *unreachableError) Error() string { return e.err.Error() }
func (e *unreachableError) Unwrap() error { return e.err }

// withMirror asks the image factory at base - ask(ctx, base, false) - and,
// when it can't be reached, its mirror: ask(ctx, mirror, true). down is
// why the factory couldn't be reached when its mirror answered instead
// (nil: the factory answered) - the mirror holds only what the factory
// built, so an answer short of "ready" must say it (mirrorShort).
func withMirror(ctx context.Context, base string, ask func(ctx context.Context, base string, mirror bool) error) (down, err error) {
	mirror := strings.TrimRight(ImageFactoryMirrorURL, "/")
	if mirror == "" || mirror == base {
		return nil, ask(ctx, base, false)
	}
	err = ask(context.WithValue(ctx, tryBudget{}, factoryTryTimeout), base, false)
	var unreachable *unreachableError
	if err == nil || !errors.As(err, &unreachable) {
		factoryDownLog.answered()
		return nil, err
	}
	factoryDownLog.note(err, mirror)
	if merr := ask(ctx, mirror, true); merr != nil {
		return nil, fmt.Errorf("%w - and %w", err, merr)
	}
	return err, nil
}

// mirrorShort is the message of an answer the factory's mirror gave
// short of "ready", the factory being down (withMirror): the mirror's
// own message alone read as if the image didn't exist, when the factory
// would build it (#916).
func mirrorShort(down error, msg string) string {
	if msg == "" {
		msg = "it has no build of this image"
	}
	return fmt.Sprintf("the image factory couldn't be reached (%v); its mirror answered instead: %s - try again once the factory answers: it builds the image then", down, msg)
}

// factoryDownLog logs the factory's failures that sent a call to its
// mirror: the first one, then at most one every factoryDownLogEvery
// until the factory answers again - the Controller's log said nothing
// of them (#916).
var factoryDownLog downLog

const factoryDownLogEvery = 5 * time.Minute

type downLog struct {
	mu     sync.Mutex
	logged time.Time
}

func (d *downLog) note(err error, mirror string) {
	d.mu.Lock()
	quiet := !d.logged.IsZero() && time.Since(d.logged) < factoryDownLogEvery
	if !quiet {
		d.logged = time.Now()
	}
	d.mu.Unlock()
	if !quiet {
		log.Printf("%v - asking its mirror %s", err, mirror) // err: "image factory: ..."
	}
}

func (d *downLog) answered() {
	d.mu.Lock()
	d.logged = time.Time{}
	d.mu.Unlock()
}
