package timesync

import (
	"math"
	"time"
)

const (
	// maxFreq is the kernel's own bound on a frequency correction, in
	// parts per million.
	maxFreq = 500.0
	// driftAgree: two measurements of the drift closer than this (or
	// than what the network lets them be trusted to) are the same drift.
	driftAgree = 5.0
)

// discipline works out the clock's frequency correction. The kernel's PLL
// would move the frequency by itself at each offset it slews, but it is
// made for a poll every few seconds: at ours, a few milliseconds of
// network jitter became hundreds of ppm, and an error that passes
// stepThreshold - stepped, never slewed - left that frequency wrong for
// good. So the PLL only slews, and the frequency is set here, from the
// drift seen between two polls.
type discipline struct {
	freq float64 // the correction the kernel has, in ppm

	last    time.Time // the last sample, zero before the first
	lastRTT time.Duration
	// drift is the last sample's, waiting for the next one to agree;
	// known is false when there's none.
	drift, trust float64
	known        bool
}

// sample takes an offset (server minus local) read at now, every earlier
// one having been corrected, and reports whether freq changed. One sample
// never changes it: a machine stopped for a while (a snapshot, a live
// migration) jumps once, a drift comes back at the next poll.
func (d *discipline) sample(now time.Time, offset, rtt time.Duration) bool {
	since, lastRTT := now.Sub(d.last), d.lastRTT
	first := d.last.IsZero()
	d.last, d.lastRTT = now, rtt
	// Asked again early: the last offset is still being slewed.
	if first || since < minPoll*3/4 {
		d.known = false
		return false
	}
	drift := float64(offset) / float64(since) * 1e6
	// An answer's offset is right to half its round trip.
	trust := float64(rtt+lastRTT) / 2 / float64(since) * 1e6
	prev, prevTrust, known := d.drift, d.trust, d.known
	d.drift, d.trust, d.known = drift, trust, true
	if !known || math.Abs(drift-prev) > max(driftAgree, min(trust, prevTrust)) {
		return false
	}
	mean := (drift + prev) / 2
	if math.Abs(mean) <= max(trust, prevTrust) {
		return false // the network's noise, as far as can be told
	}
	d.freq = min(max(d.freq+mean, -maxFreq), maxFreq)
	d.known = false // measured under the old frequency
	return true
}

// stepped says whether an offset is corrected at once rather than slewed.
func stepped(offset time.Duration) bool {
	return offset >= stepThreshold || offset <= -stepThreshold
}

// nextPoll is the wait after a successful exchange and the one after it:
// twice as long each time, from the shortest again after a step.
func nextPoll(poll, offset time.Duration) (wait, next time.Duration) {
	if stepped(offset) {
		poll = minPoll
	}
	return poll, min(poll*2, maxPoll)
}
