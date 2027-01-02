package timesync

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// guest is a clock that runs wrong by ppm (positive = slow), polled and
// corrected as Run does.
type guest struct {
	d    discipline
	now  time.Time
	poll time.Duration
	err  time.Duration // server minus local
	ppm  float64
	rtt  time.Duration
	rng  *rand.Rand

	steps int
	worst time.Duration // since the last reset
}

func newGuest(ppm float64, rtt time.Duration) *guest {
	return &guest{now: time.Unix(1_800_000_000, 0), poll: minPoll, ppm: ppm, rtt: rtt, rng: rand.New(rand.NewSource(1))}
}

// run polls for d.
func (g *guest) run(d time.Duration) {
	for end := g.now.Add(d); g.now.Before(end); {
		// What's read is off by up to half the round trip.
		read := g.err + time.Duration((g.rng.Float64()-0.5)*float64(g.rtt))
		g.d.sample(g.now, read, g.rtt)
		g.worst = max(g.worst, g.err.Abs())
		if stepped(read) {
			g.steps++
		}
		g.err -= read
		var wait time.Duration
		wait, g.poll = nextPoll(g.poll, read)
		g.now = g.now.Add(wait)
		g.err += time.Duration((g.ppm - g.d.freq) * float64(wait) / 1e6)
	}
}

func (g *guest) check(t *testing.T, what string, within float64) {
	t.Helper()
	if off := g.d.freq - g.ppm; math.Abs(off) > within {
		t.Errorf("%s: corrects %.1f ppm of %.1f", what, g.d.freq, g.ppm)
	}
}

func TestLearnsTheDrift(t *testing.T) {
	for _, ppm := range []float64{-480, -60, 17, 60, 240, 480} {
		for _, rtt := range []time.Duration{200 * time.Microsecond, 5 * time.Millisecond, 20 * time.Millisecond} {
			g := newGuest(ppm, rtt)
			g.run(6 * time.Hour)
			g.check(t, rtt.String(), float64(rtt)/float64(maxPoll)*1e6+driftAgree)
			g.steps, g.worst = 0, 0
			g.run(48 * time.Hour)
			if g.steps != 0 || g.worst > 20*time.Millisecond+rtt {
				t.Errorf("%.0f ppm, %s: %d steps once learnt, off by up to %s", ppm, rtt, g.steps, g.worst)
			}
		}
	}
}

// What a wrong frequency left by an earlier janusd becomes.
func TestRecoversFromAWrongFrequency(t *testing.T) {
	g := newGuest(-31, 5*time.Millisecond)
	g.d.freq = -500
	g.run(6 * time.Hour)
	g.check(t, "from -500", 10)
}

// A live migration: stopped for seconds, then a host whose rate differs.
func TestAJumpIsNotADrift(t *testing.T) {
	g := newGuest(20, time.Millisecond)
	g.run(12 * time.Hour)
	before := g.d.freq
	g.err += 7 * time.Second
	g.steps = 0
	g.run(time.Minute)
	if g.d.freq != before || g.steps != 1 || g.poll != 2*minPoll {
		t.Errorf("after a 7 s jump: %.1f ppm (was %.1f), %d steps, next poll %s", g.d.freq, before, g.steps, g.poll)
	}
	g.ppm += 80
	g.run(3 * time.Hour)
	g.check(t, "80 ppm more", 10)
	if g.steps != 1 {
		t.Errorf("%d steps, want the jump's only", g.steps)
	}
}

func TestBounded(t *testing.T) {
	g := newGuest(900, time.Millisecond)
	g.run(6 * time.Hour)
	if g.d.freq != maxFreq {
		t.Errorf("%.1f ppm", g.d.freq)
	}
}

// Queries closer than minPoll - a kick, a clocksource change - teach
// nothing: the last offset is still being slewed.
func TestEarlySamplesTeachNothing(t *testing.T) {
	var d discipline
	now := time.Unix(1_800_000_000, 0)
	for range 10 {
		now = now.Add(5 * time.Second)
		if d.sample(now, 10*time.Millisecond, time.Millisecond) {
			t.Fatalf("learnt %.1f ppm", d.freq)
		}
	}
}

func TestSlewTimexHoldsTheFrequency(t *testing.T) {
	tx := slewTimex(5*time.Millisecond, 2*time.Millisecond, -60.5)
	if tx.Status&unix.STA_FREQHOLD == 0 || tx.Modes&unix.ADJ_FREQUENCY == 0 || tx.Freq != int64(-60.5*65536) || tx.Offset != 5_000_000 {
		t.Errorf("%+v", tx)
	}
}
