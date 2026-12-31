package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Everything a session shows is derived from what the charger reported (facts, append-only) plus the operator's
// corrections. derive is pure: it sorts its input, so any arrival order and any repetition of frames gives the same result.

type Stop struct {
	At     time.Time
	Bad    bool // the charger's clock was unusable, At is the receive time
	Meter  *int64
	Reason string
	UID    string
}

type Reading struct {
	At     time.Time
	Wh     int64
	HasWh  bool // a power-only sample carries no energy
	PowerW *int64
}

// Corr is the operator's overlay; nil/false means "as reported".
type Corr struct {
	SetPerson  bool
	Person     *int64
	Note       string
	Start, End *time.Time
	MeterStart *int64
	MeterStop  *int64
	Ignored    bool
	ReviewedFP string
}

type Facts struct {
	Orphan     bool // a stop without a known start
	Start      time.Time
	StartBad   bool
	MeterStart *int64
	Stops      []Stop
	Readings   []Reading
	Lost       bool         // the sweeper decided the final stop will not come
	Next       *NextSession // the next session on the connector, an ignored one included: it still ends this one
	Frozen     *Frozen      // the highest billed end on the connector since the register last restarted below this session's start
	FrozenNext *Frozen      // the lowest start of a later billed session at or above this one's start, if the register did not restart in between
	Late       bool         // energy arrived after billing and the statement was cancelled
	Person     *int64       // owner of the card when the session (effectively) started
	Corr       Corr
}

// NextSession is the neighbour as it is now. MeterStart (corrections included) is that of the first one that is not
// ignored: an ignored session ends the one before it but gives no boundary.
type NextSession struct{ MeterStart *int64 }

// Frozen is a billed reading on a statement: an End this session must not start below, or (FrozenNext) the Start of a
// later session it must not end above.
type Frozen struct {
	End       int64
	Statement string
}

type Derived struct {
	State                       string // active, completed, estimated
	Start                       time.Time
	End                         *time.Time
	MeterStart, MeterStop, Last *int64
	LastAt                      *time.Time
	PowerW                      *int64
	Reason, StopUID             string
	Review                      string
	Energy                      int64
	Person                      *int64
	Note                        string
	Ignored                     bool
	Raw                         int64  // energy from the charger's messages alone, without corrections
	Overlap                     bool   // hard block: the register cannot have moved on twice; no confirmation closes it
	OverlapNote                 string // which neighbour is in the way
	FP                          string // hash of the facts, the boundary where it limits this session, and the owner: a confirmed review holds only while it is unchanged
	Ver                         string // FP plus corrections: what the operator saw
	off                         int64  // added to the readings of a charger that counts per transaction
}

const tolerance = 100

// ImplausibleWh is the most one session may charge without a second look: it catches a wrong start reading, typos and lost digits.
const ImplausibleWh = 200_000

var codeOrder = []string{"orphan", "start_ts", "stop_ts", "no-meter-start", "no-meter-stop", "relative", "negative", "lower-stop", "extended", "estimated", "late-energy", "implausible", "changed-after-review", "overlap"}

func p64(v int64) *int64 { return &v }

func maxP(a *int64, b int64) *int64 {
	if a == nil || b > *a {
		return &b
	}
	return a
}

func derive(f Facts) Derived {
	all := append([]Reading(nil), f.Readings...)
	sort.Slice(all, func(i, j int) bool { return all[i].At.Before(all[j].At) })
	var rs []Reading
	for _, r := range all {
		if r.HasWh {
			rs = append(rs, r)
		}
	}
	sort.Slice(rs, func(i, j int) bool {
		if !rs[i].At.Equal(rs[j].At) {
			return rs[i].At.Before(rs[j].At)
		}
		return rs[i].Wh < rs[j].Wh
	})
	codes := map[string]bool{}
	if f.Orphan {
		codes["orphan"] = true
	} else if f.MeterStart == nil {
		codes["no-meter-start"] = true
	}
	if f.StartBad {
		codes["start_ts"] = true
	}
	// a charger that counts per transaction reports readings far below meterStart: shift them onto the lifetime register
	ms := f.MeterStart
	var off int64
	for _, r := range rs {
		if r.Wh > 0 {
			if ms != nil && *ms-r.Wh > 1000 {
				off = *ms
			}
			break
		}
	}
	var top *int64
	var topAt, lastAt *time.Time
	for i := range rs {
		v := rs[i].Wh + off
		if top == nil || v > *top {
			top, topAt = p64(v), &rs[i].At
		}
		lastAt = &rs[i].At
	}
	// stops: absolute or relative, whichever is not below the readings
	type sv struct {
		Stop
		V *int64
	}
	var st []sv
	for _, s := range f.Stops {
		x := sv{Stop: s}
		if s.Meter != nil {
			m := *s.Meter
			x.V = p64(m)
			if ms != nil && (off > 0 || m > 0 && *ms-m > 1000) {
				codes["relative"] = true
				if top == nil || m < *top-tolerance {
					x.V = p64(m + *ms)
				}
			}
		}
		st = append(st, x)
	}
	val := func(x sv) int64 {
		if x.V == nil {
			return -1 << 62
		}
		return *x.V
	}
	sort.Slice(st, func(i, j int) bool {
		a, b := st[i], st[j]
		switch {
		case !a.At.Equal(b.At):
			return a.At.Before(b.At)
		case val(a) != val(b):
			return val(a) < val(b)
		case a.Reason != b.Reason:
			return a.Reason < b.Reason
		}
		return a.UID < b.UID
	})
	top2 := top
	for _, x := range st {
		if x.V != nil {
			top2 = maxP(top2, *x.V)
		}
	}
	// The next session limits this one only if its start is a real register value at or above this session's own start;
	// otherwise the register restarted or counts per transaction and says nothing about this session.
	effStart := ms
	if f.Corr.MeterStart != nil {
		effStart = f.Corr.MeterStart
	}
	var bnd *int64
	if f.Next != nil && f.Next.MeterStart != nil && *f.Next.MeterStart > 0 && (effStart == nil || *f.Next.MeterStart >= *effStart) {
		bnd = f.Next.MeterStart
	}
	bound := func(v int64) int64 {
		if bnd != nil && v > *bnd {
			v = *bnd
		}
		if ms != nil && v < *ms {
			v = *ms
		}
		return v
	}
	d := Derived{Start: f.Start, Last: top2, LastAt: lastAt, Person: f.Person, Note: f.Corr.Note, MeterStart: ms, off: off}
	if f.Corr.SetPerson {
		d.Person = f.Corr.Person
	}
	var endV *int64
	var final *sv
	if len(st) > 0 {
		final = &st[len(st)-1]
	}
	cont := false
	if final != nil && final.V != nil {
		for _, r := range rs {
			if r.At.After(final.At) && r.Wh+off > *final.V+tolerance {
				cont = true
			}
		}
	}
	switch {
	case final == nil && (f.Lost || f.Next != nil):
		d.State, codes["estimated"] = "estimated", true
		e := f.Start
		if lastAt != nil {
			e = *lastAt
		}
		d.End = &e
		if top != nil {
			endV = p64(bound(*top))
		} else if ms != nil {
			endV = ms
		}
	case final == nil || cont && f.Next == nil && !f.Lost:
		d.State = "active"
		d.PowerW = lastPower(all)
	case cont: // the stop was provisional and the session ran on, but nothing follows: it ends at the highest reading
		d.State, codes["extended"] = "completed", true
		e := *topAt
		d.End, endV = &e, p64(bound(*top2))
		d.Reason, d.StopUID = final.Reason, final.UID
	default:
		d.State = "completed"
		e := final.At
		if final.Bad {
			codes["stop_ts"] = true
		}
		if e.Before(f.Start) {
			e, codes["stop_ts"] = f.Start, true
		}
		d.End, d.Reason, d.StopUID = &e, final.Reason, final.UID
		if final.V != nil {
			endV = final.V
		} else {
			codes["no-meter-stop"] = true
			if top2 != nil {
				endV = top2
			} else {
				endV = ms
			}
		}
		if top2 != nil && *top2 > *endV+tolerance {
			codes["lower-stop"] = true
		}
	}
	d.MeterStop = endV
	if ms != nil && endV != nil && *endV < *ms {
		codes["negative"] = true
	}
	if f.Late {
		codes["late-energy"] = true
	}
	energy := func(from, to *int64) int64 {
		if from == nil {
			return 0
		}
		end := from
		switch {
		case to != nil:
			end = to
		case d.Last != nil:
			end = d.Last
		}
		return max(0, *end-*from)
	}
	rawStart := ms // what the charger's messages alone say; a start only the operator supplied serves as baseline so late energy shows
	if rawStart == nil {
		rawStart = f.Corr.MeterStart
	}
	d.Raw = energy(rawStart, d.MeterStop)
	// corrections are an overlay on the derived values
	c := f.Corr
	if c.Start != nil {
		d.Start = *c.Start
	}
	if c.End != nil && d.State != "active" {
		d.End = c.End
	}
	if c.MeterStart != nil {
		d.MeterStart = c.MeterStart
	}
	if c.MeterStop != nil && d.State != "active" {
		d.MeterStop = c.MeterStop
	}
	d.Ignored = c.Ignored
	if !d.Ignored {
		d.Energy = energy(d.MeterStart, d.MeterStop)
	}
	if d.State != "active" && d.Energy > ImplausibleWh {
		codes["implausible"] = true
	}
	// overlap: the end is above the next session's start. Equal starts are an ordinary review a confirmation closes;
	// a start below the next one (or missing) is a hard block. A billed end above this start is the same on the other side.
	var why []string
	if !d.Ignored && d.State != "active" {
		if d.MeterStop != nil && bnd != nil && *d.MeterStop > *bnd+tolerance {
			if d.MeterStart != nil && *d.MeterStart == *bnd {
				codes["overlap"] = true
			} else {
				why = append(why, "ends above the start of the next session")
			}
		}
		if f.Frozen != nil && d.MeterStart != nil && *d.MeterStart > 0 && f.Frozen.End > *d.MeterStart+tolerance {
			why = append(why, "starts below the end of an already billed session (statement "+f.Frozen.Statement+")")
		}
		if n := f.FrozenNext; n != nil && d.MeterStart != nil && *d.MeterStart > 0 && d.MeterStop != nil && n.End > *d.MeterStart-tolerance && n.End < *d.MeterStop-tolerance {
			why = append(why, "ends above the start of an already billed session (statement "+n.Statement+")")
		}
	}
	hard := len(why) > 0
	var cs []string
	for _, c := range codeOrder {
		if codes[c] {
			cs = append(cs, c)
		}
	}
	var fpBound *int64 // the boundary counts as a fact only where it cuts into this session
	if bnd != nil {
		reach := d.MeterStop
		if top2 != nil && (reach == nil || *top2 > *reach) {
			reach = top2
		}
		if reach != nil && *bnd+tolerance < *reach {
			fpBound = bnd
		}
	}
	d.FP = factsHash(f, d.State != "active", fpBound)
	// a session without complete, ordered values never has a closed review
	incomplete := d.State != "active" && (d.MeterStart == nil || d.MeterStop == nil || d.End == nil || *d.MeterStop < *d.MeterStart || d.End.Before(d.Start))
	d.Review = strings.Join(cs, ",")
	switch {
	case f.Corr.ReviewedFP == "pending":
		if d.Review == "" && !hard {
			d.Review = "pending"
		}
	case f.Corr.ReviewedFP == d.FP && !incomplete:
		d.Review = ""
	case f.Corr.ReviewedFP != "" && f.Corr.ReviewedFP != d.FP:
		d.Review = strings.Join(append(cs, "changed-after-review"), ",")
	}
	d.Ver = hashOf(d.FP, fmt.Sprintf("%v|%v|%s|%v|%v|%v|%v|%v|%v|%s", f.Corr.SetPerson, nz(f.Corr.Person), f.Corr.Note, nzt(f.Corr.Start), nzt(f.Corr.End), nz(f.Corr.MeterStart), nz(f.Corr.MeterStop), f.Corr.Ignored, f.Late, f.Corr.ReviewedFP))
	if d.Ignored {
		d.Review = ""
	} else if hard {
		d.Overlap, d.OverlapNote = true, strings.Join(why, " and ") // never closed by a confirmation
		if !strings.Contains(","+d.Review+",", ",overlap,") {
			d.Review = strings.TrimPrefix(d.Review+",overlap", ",")
		}
	}
	return d
}

func hashOf(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:8])
}

func nz(p *int64) any {
	if p == nil {
		return "-"
	}
	return *p
}

func nzt(p *time.Time) any {
	if p == nil {
		return "-"
	}
	return p.Unix()
}

// factsHash covers every normalized fact of the session (start, each stop, each reading while it is not running), the meter
// start of the next session and the card owner. It deliberately does not cover the derived result.
func factsHash(f Facts, readings bool, bound *int64) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%v|%d|%v|%v|%v|%v|", f.Orphan, f.Start.Unix(), f.StartBad, nz(f.MeterStart), f.Lost, f.Late)
	stops := append([]Stop(nil), f.Stops...)
	sort.Slice(stops, func(i, j int) bool {
		a, c := stops[i], stops[j]
		return fmt.Sprint(a.At.Unix(), nz(a.Meter), a.Reason, a.UID, a.Bad) < fmt.Sprint(c.At.Unix(), nz(c.Meter), c.Reason, c.UID, c.Bad)
	})
	for _, x := range stops {
		fmt.Fprintf(&b, "x%d,%v,%v,%s,%s;", x.At.Unix(), x.Bad, nz(x.Meter), x.Reason, x.UID)
	}
	if readings {
		rs := append([]Reading(nil), f.Readings...)
		sort.Slice(rs, func(i, j int) bool {
			return rs[i].At.Before(rs[j].At) || rs[i].At.Equal(rs[j].At) && rs[i].Wh < rs[j].Wh
		})
		for _, r := range rs {
			if r.HasWh {
				fmt.Fprintf(&b, "r%d,%d;", r.At.Unix(), r.Wh)
			}
		}
	}
	if bound != nil {
		fmt.Fprintf(&b, "n%d|", *bound)
	}
	fmt.Fprintf(&b, "w%v", nz(f.Person))
	return hashOf(b.String())
}

// lastPower is the reported power of the newest reading, or the average between the last two readings.
func lastPower(rs []Reading) *int64 {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].PowerW != nil {
			return rs[i].PowerW
		}
		if i > 0 && rs[i].HasWh && rs[i-1].HasWh && rs[i].Wh >= rs[i-1].Wh {
			if dt := rs[i].At.Sub(rs[i-1].At).Seconds(); dt > 0 {
				return p64(int64(float64(rs[i].Wh-rs[i-1].Wh)*3600/dt + 0.5))
			}
		}
		return nil
	}
	return nil
}

// Billable is the one rule for "can go on a statement": finished (estimated and confirmed included), no open review, complete
// ordered readings, a person and a price.
func (x Session) Billable() bool { return x.BillableIgnoringPrice() && x.AmountCents != nil }

// BillableIgnoringPrice is Billable without the price: the overview and the counters use it, so a missing price shows as such.
func (x Session) BillableIgnoringPrice() bool {
	return (x.State == "completed" || x.State == "estimated") && !x.NeedsReview && !x.Ignored && x.MeterStartWh != nil && x.MeterStopWh != nil &&
		*x.MeterStopWh >= *x.MeterStartWh && x.PersonID != nil
}

// Attention is the one rule behind the overview warnings, the metrics and the list filters: a session that is neither
// ignored nor billed needs review, a person or has unattributed energy before it.
func (x Session) Attention() (review, unassigned, gap bool) {
	if x.Ignored || x.Billed {
		return
	}
	return x.NeedsReview, x.PersonID == nil, x.GapBeforeWh != nil
}
