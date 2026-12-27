package store

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 3, 10, 8, 0, 0, 0, time.UTC)

func at(m int) time.Time         { return t0.Add(time.Duration(m) * time.Minute) }
func rd(m int, wh int64) Reading { return Reading{At: at(m), Wh: wh, HasWh: true} }
func stp(m int, wh int64, reason string) Stop {
	return Stop{At: at(m), Meter: p64(wh), Reason: reason}
}

func TestDerive(t *testing.T) {
	cases := []struct {
		name   string
		f      Facts
		state  string
		energy int64
		review string
		end    *int64
	}{
		{"plain", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(60, 6000, "Local")}}, "completed", 5000, "", p64(6000)},
		{"no stop yet is active, energy from the last reading", Facts{Start: t0, MeterStart: p64(1000), Readings: []Reading{rd(10, 2500)}}, "active", 1500, "", nil},
		{"lost stop is estimated from the last reading", Facts{Start: t0, MeterStart: p64(1000), Readings: []Reading{rd(10, 2500)}, Lost: true}, "estimated", 1500, "estimated", p64(2500)},
		{"a newer session also ends it", Facts{Start: t0, MeterStart: p64(1000), Readings: []Reading{rd(10, 2500)}, Next: &NextSession{MeterStart: p64(2600)}}, "estimated", 1500, "estimated", p64(2500)},
		{"stop reordered before readings: highest wins, nothing underbilled", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(60, 6000, "Local")}, Readings: []Reading{rd(70, 6400)}, Next: &NextSession{MeterStart: p64(6400)}}, "completed", 5400, "extended", p64(6400)},
		{"provisional power-loss stop and the session runs on", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(20, 3000, "PowerLoss")}, Readings: []Reading{rd(10, 2500), rd(30, 4000)}}, "active", 3000, "", nil},
		{"provisional then final: latest stop wins", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(20, 3000, "PowerLoss"), stp(50, 5000, "EVDisconnected")}, Readings: []Reading{rd(30, 4000)}}, "completed", 4000, "", p64(5000)},
		{"stop below a reading seen earlier", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(60, 3000, "Local")}, Readings: []Reading{rd(30, 5000)}}, "completed", 2000, "lower-stop", p64(3000)},
		{"per-session register is converted", Facts{Start: t0, MeterStart: p64(50000), Stops: []Stop{stp(60, 4000, "Local")}, Readings: []Reading{rd(10, 900), rd(30, 2500)}}, "completed", 4000, "relative", p64(54000)},
		{"missing start meter", Facts{Start: t0, Stops: []Stop{stp(60, 4000, "Local")}}, "completed", 0, "no-meter-start", p64(4000)},
		{"stop without a meter", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{{At: at(60), Reason: "Local"}}, Readings: []Reading{rd(30, 3000)}}, "completed", 2000, "no-meter-stop", nil},
		{"implausible start clock", Facts{Start: t0, StartBad: true, MeterStart: p64(1000), Stops: []Stop{stp(60, 3000, "Local")}}, "completed", 2000, "start_ts", p64(3000)},
		{"end before start", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(-5, 3000, "Local")}}, "completed", 2000, "stop_ts", p64(3000)},
		{"meter went backwards", Facts{Start: t0, MeterStart: p64(5000), Stops: []Stop{stp(60, 4000, "Local")}}, "completed", 0, "negative", p64(4000)},
		{"ignored is never energy", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(60, 6000, "Local")}, Corr: Corr{Ignored: true}}, "completed", 0, "", p64(6000)},
		{"late energy after a cancelled statement", Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(60, 6000, "Local")}, Late: true}, "completed", 5000, "late-energy", p64(6000)},
	}
	for _, c := range cases {
		d := derive(c.f)
		var end *int64
		if d.State == "active" {
			end = nil
		} else {
			end = d.MeterStop
		}
		if d.State != c.state || d.Energy != c.energy || d.Review != c.review || (c.end != nil && (end == nil || *end != *c.end)) {
			t.Errorf("%s: got state=%s energy=%d review=%q end=%v; want %s %d %q %v", c.name, d.State, d.Energy, d.Review, end, c.state, c.energy, c.review, c.end)
		}
	}
}

// the same facts in any order, repeated, derive the same session
func TestDeriveIgnoresOrderAndRepetition(t *testing.T) {
	f := Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(20, 3000, "PowerLoss"), stp(50, 5000, "Local"), stp(50, 5000, "Local")},
		Readings: []Reading{rd(10, 2500), rd(30, 4000), rd(30, 4000), rd(45, 4800)}}
	want := derive(f)
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 50; i++ {
		g := f
		g.Stops = append([]Stop(nil), f.Stops...)
		g.Readings = append([]Reading(nil), f.Readings...)
		rng.Shuffle(len(g.Stops), func(a, b int) { g.Stops[a], g.Stops[b] = g.Stops[b], g.Stops[a] })
		rng.Shuffle(len(g.Readings), func(a, b int) { g.Readings[a], g.Readings[b] = g.Readings[b], g.Readings[a] })
		got := derive(g)
		if got.Energy != want.Energy || got.State != want.State || got.Review != want.Review || got.FP != want.FP {
			t.Fatalf("order changed the result: %+v vs %+v", got, want)
		}
	}
}

func TestDeriveCorrectionsAndReviewFingerprint(t *testing.T) {
	f := Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(60, 3000, "Local")}, Readings: []Reading{rd(30, 5000)}}
	d := derive(f)
	if d.Review != "lower-stop" {
		t.Fatal(d.Review)
	}
	f.Corr.ReviewedFP = d.FP // confirmed as it is
	if d = derive(f); d.Review != "" || d.Energy != 2000 {
		t.Fatalf("confirmation did not close the review: %+v", d)
	}
	f.Stops = append(f.Stops, stp(90, 3500, "Local")) // the facts changed after the confirmation
	if d = derive(f); !strings.Contains(d.Review, "changed-after-review") {
		t.Fatalf("a changed derivation must reopen the review: %+v", d)
	}
	f.Corr = Corr{MeterStop: p64(5600)}
	if d = derive(f); d.Energy != 4600 || d.MeterStop == nil || *d.MeterStop != 5600 {
		t.Fatalf("correction not applied: %+v", d)
	}
}

func TestBillablePredicate(t *testing.T) {
	ok := Session{State: "completed", MeterStartWh: p64(1000), MeterStopWh: p64(2000), PersonID: p64(1), AmountCents: p64(5)}
	if !ok.Billable() {
		t.Fatal("a complete session is billable")
	}
	for name, mut := range map[string]func(*Session){
		"active":    func(s *Session) { s.State = "active" },
		"review":    func(s *Session) { s.NeedsReview = true },
		"ignored":   func(s *Session) { s.Ignored = true },
		"no stop":   func(s *Session) { s.MeterStopWh = nil },
		"unordered": func(s *Session) { s.MeterStopWh = p64(500) },
		"no person": func(s *Session) { s.PersonID = nil },
		"no price":  func(s *Session) { s.AmountCents = nil },
	} {
		x := ok
		mut(&x)
		if x.Billable() {
			t.Errorf("%s must not be billable", name)
		}
	}
}

// P3-2: an absolute stop a Wh below a shifted relative reading is still absolute
func TestAbsoluteStopWithinToleranceOfRelativeReading(t *testing.T) {
	f := Facts{Start: t0, MeterStart: p64(100000), Stops: []Stop{stp(60, 105000, "Local")}, Readings: []Reading{rd(10, 1000), rd(30, 5001)}}
	d := derive(f)
	if d.Energy != 5000 || d.MeterStop == nil || *d.MeterStop != 105000 {
		t.Fatalf("%+v", d)
	}
}

// a session without complete ordered values never has a closed review, even with a matching confirmation
func TestIncompleteIsNeverConfirmed(t *testing.T) {
	f := Facts{Start: t0, Stops: []Stop{stp(60, 4000, "Local")}}
	d := derive(f)
	f.Corr.ReviewedFP = d.FP
	if d = derive(f); d.Review == "" {
		t.Fatalf("closed: %+v", d)
	}
}

// the fingerprint covers every reading and the next session's start, not the derived result
func TestFingerprintCoversAllFacts(t *testing.T) {
	f := Facts{Start: t0, MeterStart: p64(1000), Stops: []Stop{stp(60, 3000, "Local")}, Readings: []Reading{rd(30, 5000)}}
	base := derive(f).FP
	g := f
	g.Readings = append([]Reading{rd(40, 9000)}, f.Readings...)
	h := f
	h.Next = &NextSession{MeterStart: p64(4000)}
	i := f
	i.Person = p64(3)
	for n, x := range []Facts{g, h, i} {
		if derive(x).FP == base {
			t.Errorf("case %d: fingerprint unchanged", n)
		}
	}
}

// b): more than 200 kWh is implausible, exactly 200 is not
func TestImplausibleThreshold(t *testing.T) {
	if d := derive(Facts{Start: t0, MeterStart: p64(0), Stops: []Stop{stp(60, ImplausibleWh, "Local")}}); d.Review != "" {
		t.Fatalf("%q", d.Review)
	}
	if d := derive(Facts{Start: t0, MeterStart: p64(0), Stops: []Stop{stp(60, ImplausibleWh+1, "Local")}}); d.Review != "implausible" {
		t.Fatalf("%q", d.Review)
	}
}
