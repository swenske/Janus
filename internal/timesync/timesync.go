// Package timesync keeps the node's clock on time without an NTP daemon:
// janusd queries the NTP servers itself (SNTP, github.com/beevik/ntp)
// and disciplines the kernel clock through adjtimex(2) - a step for a
// large error, the kernel's own phase-locked loop for the rest. Marking
// the clock synchronized also lets the kernel copy system time to the
// hardware clock every 11 minutes on x86 (CONFIG_GENERIC_CMOS_UPDATE).
//
// The servers come from the node's network configuration: configured
// ones, else those the boot DHCP lease gave, else pool.ntp.org (see
// internal/netconfig.EffectiveNTP).
//
// SNTP isn't authenticated; NTS would be, at a much larger cost.
package timesync

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/beevik/ntp"
	"golang.org/x/sys/unix"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

const (
	// stepThreshold: a larger error is corrected at once, a smaller one
	// slewed (ntpd's own 128 ms).
	stepThreshold = 128 * time.Millisecond
	minPoll       = 64 * time.Second
	maxPoll       = 1024 * time.Second
	// Until the first success, retry quickly: a node's first boot waits
	// on it before generating its certificates.
	unsyncedRetry = 10 * time.Second
	syncedRetry   = time.Minute
	queryTimeout  = 5 * time.Second
	// recheckEvery: how often, between polls, Run asks the kernel whether
	// it still holds the clock synchronized. The kernel drops that status
	// whenever its clocksource changes - the TSC refined a second after
	// boot, a watchdog verdict - and a node that synchronized before
	// that would otherwise report itself unsynchronized, and the kernel
	// wouldn't write the RTC, until the next poll a minute or more later.
	recheckEvery = 5 * time.Second
)

// Options configures a Service.
type Options struct {
	// Manage enables adjusting the clock. Off (janusd on a developer's
	// machine, or in a container), the Service only reports.
	Manage bool
	// Servers returns the servers to use ("host" or "host:port") and
	// where they came from.
	Servers func() (servers []string, source string)

	// For tests.
	query  func(addr string) (*ntp.Response, error)
	adjust func(offset, rtt time.Duration, freq float64) error
	// kernelFreq reads the frequency correction the kernel has, in ppm.
	kernelFreq func() float64
	// kernelSynced reads whether the kernel holds the clock synchronized
	// (adjtimex); recheck is recheckEvery. Both for tests.
	kernelSynced func() bool
	recheck      time.Duration
}

// Service is the node's clock synchronization.
type Service struct {
	opts Options
	kick chan struct{}

	mu         sync.Mutex
	synced     chan struct{} // closed at the first successful exchange
	syncedOnce bool
	lastServer string
	lastSync   time.Time
	offset     time.Duration
	stratum    uint8
	lastErr    string

	clock discipline // syncOnce's only
}

func New(opts Options) *Service {
	if opts.query == nil {
		opts.query = func(addr string) (*ntp.Response, error) {
			return ntp.QueryWithOptions(addr, ntp.QueryOptions{Timeout: queryTimeout})
		}
	}
	if opts.adjust == nil {
		opts.adjust = adjustClock
		if opts.kernelFreq == nil {
			opts.kernelFreq = kernelFreq
		}
	}
	if opts.kernelSynced == nil {
		opts.kernelSynced = kernelSynced
	}
	if opts.recheck == 0 {
		opts.recheck = recheckEvery
	}
	s := &Service{opts: opts, kick: make(chan struct{}, 1), synced: make(chan struct{})}
	if opts.Manage && opts.kernelFreq != nil {
		s.clock.freq = opts.kernelFreq() // a restarted janusd goes on with it
	}
	return s
}

// Kick makes the Service query again soon - the servers changed.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// WaitSynced waits for the first successful exchange, up to timeout.
func (s *Service) WaitSynced(timeout time.Duration) bool {
	// Checked first on its own: with a short timeout, a select over both
	// would pick at random when both are ready.
	select {
	case <-s.synced:
		return true
	default:
	}
	select {
	case <-s.synced:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Run synchronizes until ctx ends.
func (s *Service) Run(ctx context.Context) {
	poll := minPoll
	for {
		var wait time.Duration
		if err := s.syncOnce(); err != nil {
			s.mu.Lock()
			wait = syncedRetry
			if !s.syncedOnce {
				wait = unsyncedRetry
			}
			s.mu.Unlock()
			poll = minPoll
		} else {
			s.mu.Lock()
			wait, poll = nextPoll(poll, s.offset)
			s.mu.Unlock()
		}
		early, ok := s.wait(ctx, wait)
		if !ok {
			return
		}
		if early {
			poll = minPoll
		}
	}
}

// wait sleeps d, cut short (early) by a kick or by the kernel having
// dropped the synchronized status this Service set - a clocksource
// change clears it (recheckEvery) - so the next poll restores it now
// rather than minutes later. ok is false once ctx ended.
func (s *Service) wait(ctx context.Context, d time.Duration) (early, ok bool) {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	recheck := time.NewTicker(s.opts.recheck)
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, false
		case <-s.kick:
			return true, true
		case <-deadline.C:
			return false, true
		case <-recheck.C:
			s.mu.Lock()
			synced := s.syncedOnce && s.lastErr == ""
			s.mu.Unlock()
			if s.opts.Manage && synced && !s.opts.kernelSynced() {
				log.Printf("timesync: the kernel dropped the synchronized status (its clocksource changed?) - synchronizing again")
				return true, true
			}
		}
	}
}

// kernelSynced is the kernel's own view of the clock (adjtimex): not in
// error, and not marked unsynchronized.
func kernelSynced() bool {
	var tx unix.Timex
	state, err := unix.Adjtimex(&tx)
	return err == nil && state != unix.TIME_ERROR && tx.Status&unix.STA_UNSYNC == 0
}

// syncOnce queries the servers in order until one answers validly, and
// corrects the clock with its answer.
func (s *Service) syncOnce() error {
	servers, _ := s.opts.Servers()
	var errs []error
	for _, server := range servers {
		resp, err := s.opts.query(server)
		if err == nil {
			err = resp.Validate()
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", server, err))
			continue
		}
		if s.opts.Manage {
			learnt := s.clock.sample(time.Now(), resp.ClockOffset, resp.RTT)
			if err := s.opts.adjust(resp.ClockOffset, resp.RTT, s.clock.freq); err != nil {
				errs = append(errs, fmt.Errorf("adjust the clock: %w", err))
				break
			}
			if learnt {
				log.Printf("timesync: clock frequency corrected by %+.1f ppm", s.clock.freq)
			}
		}
		s.mu.Lock()
		first := !s.syncedOnce
		s.syncedOnce = true
		s.lastServer, s.lastSync, s.offset, s.stratum, s.lastErr = server, time.Now(), resp.ClockOffset, resp.Stratum, ""
		s.mu.Unlock()
		if first {
			close(s.synced)
			log.Printf("timesync: synchronized with %s (offset %s)", server, resp.ClockOffset)
		}
		return nil
	}
	if len(servers) == 0 {
		errs = append(errs, errors.New("no NTP server"))
	}
	err := errors.Join(errs...)
	s.mu.Lock()
	s.lastErr = err.Error()
	s.mu.Unlock()
	return err
}

// Status reports the synchronization. "synchronized" is the kernel's own
// view (adjtimex), not just this Service's last success.
func (s *Service) Status() *janusv1beta1.TimeStatus {
	servers, source := s.opts.Servers()
	s.mu.Lock()
	st := &janusv1beta1.TimeStatus{
		Servers: servers, Source: source, LastServer: s.lastServer,
		OffsetNs: int64(s.offset), Stratum: uint32(s.stratum), Error: s.lastErr,
	}
	if !s.lastSync.IsZero() {
		st.LastSyncUnix = s.lastSync.Unix()
	}
	s.mu.Unlock()
	st.Synchronized = s.opts.kernelSynced()
	return st
}

// kernelFreq is the frequency correction the kernel applies, in ppm.
func kernelFreq() float64 {
	var tx unix.Timex
	if _, err := unix.Adjtimex(&tx); err != nil {
		return 0
	}
	return float64(tx.Freq) / (1 << 16)
}

// adjustClock corrects the kernel clock by offset (server minus local):
// a step if it's large, otherwise the kernel's PLL slews it. Either way
// the clock then runs with freq (ppm) and is marked synchronized, with
// the round trip as its error bound.
func adjustClock(offset, rtt time.Duration, freq float64) error {
	slew := offset
	if stepped(offset) {
		tx := unix.Timex{Modes: unix.ADJ_SETOFFSET | unix.ADJ_NANO}
		sec := int64(offset / time.Second)
		nsec := int64(offset % time.Second)
		if nsec < 0 { // the kernel wants 0 <= nsec < 1e9
			sec--
			nsec += int64(time.Second)
		}
		tx.Time.Sec, tx.Time.Usec = sec, nsec // Usec holds nanoseconds with ADJ_NANO
		if _, err := unix.Adjtimex(&tx); err != nil {
			return fmt.Errorf("step by %s: %w", offset, err)
		}
		log.Printf("timesync: clock stepped by %s", offset)
		slew = 0
	}
	tx := slewTimex(slew, rtt, freq)
	if _, err := unix.Adjtimex(&tx); err != nil {
		return fmt.Errorf("discipline: %w", err)
	}
	return nil
}

// slewTimex asks the kernel to slew the clock by slew - 98 % of it done
// within minPoll - and to run it at freq. STA_FREQHOLD keeps the PLL from
// moving the frequency itself (see discipline).
func slewTimex(slew, rtt time.Duration, freq float64) unix.Timex {
	errUS := max(rtt/2, time.Millisecond).Microseconds()
	return unix.Timex{
		Modes: unix.ADJ_OFFSET | unix.ADJ_FREQUENCY | unix.ADJ_TIMECONST | unix.ADJ_STATUS | unix.ADJ_NANO |
			unix.ADJ_MAXERROR | unix.ADJ_ESTERROR,
		Offset:   int64(slew),
		Freq:     int64(freq * (1 << 16)),
		Constant: 2,                                                // the kernel's default: 16 s
		Status:   unix.STA_PLL | unix.STA_FREQHOLD | unix.STA_NANO, // STA_UNSYNC cleared
		Maxerror: errUS,
		Esterror: errUS,
	}
}
