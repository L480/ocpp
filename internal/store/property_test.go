package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"testing"
	"time"
)

// A charger's life is a set of frames. Whatever the order they arrive in, however often they repeat, the derived
// sessions must be identical, and every Wh of the register is on a session or in a reported gap.

type frame struct {
	tx   int
	kind string // start, read, prov, final
	at   time.Time
	wh   int64 // as reported (relative for per-transaction registers)
	bad  bool  // the charger's clock is wrong
}

type life struct {
	frames    []frame
	starts    []int64
	lost      []bool
	ends      []int64 // register at the end of every session (what the charger knows)
	startAt   []time.Time
	endAt     []time.Time // true end: the final stop, or the last reading of a lost session
	endTruth  int64       // register at the end of the last session (what the charger knows)
	lastKnown bool        // the last session got its final stop
}

func genLife(rng *rand.Rand, base time.Time) life {
	var l life
	reg := int64(100000 + rng.Intn(5000))
	n := 2 + rng.Intn(4)
	for i := 0; i < n; i++ {
		reg += int64(rng.Intn(3)) * 700 // used between sessions: a gap
		s := reg
		l.starts = append(l.starts, s)
		rel := rng.Intn(4) == 0
		off := int64(0)
		if rel {
			off = s
		}
		at := base.Add(time.Duration(i) * 3 * time.Hour)
		l.frames = append(l.frames, frame{tx: i, kind: "start", at: at, wh: s})
		l.startAt = append(l.startAt, at)
		endAt := at
		m := s
		k := 1 + rng.Intn(5)
		prov := -1
		if k > 1 && rng.Intn(3) == 0 {
			prov = rng.Intn(k - 1)
		}
		var provWh int64
		for j := 0; j < k; j++ {
			m += 600 + int64(rng.Intn(2500))
			t := at.Add(time.Duration(j+1) * 10 * time.Minute)
			l.frames = append(l.frames, frame{tx: i, kind: "read", at: t, wh: m - off})
			endAt = t
			if j == prov {
				provWh = m
				l.frames = append(l.frames, frame{tx: i, kind: "prov", at: t.Add(time.Second), wh: provWh - off})
			}
		}
		last := i == n-1
		lost := rng.Intn(3) == 0
		l.lost = append(l.lost, lost)
		end := m
		if !lost {
			end = m + int64(rng.Intn(2))*400
			f := frame{tx: i, kind: "final", at: at.Add(time.Duration(k+1) * 10 * time.Minute), wh: end - off}
			endAt = f.at
			if rng.Intn(8) == 0 {
				f.bad = true
			}
			l.frames = append(l.frames, f)
		} else {
			end = m + int64(rng.Intn(300))
		}
		l.ends, l.endAt = append(l.ends, end), append(l.endAt, endAt)
		if last {
			l.endTruth, l.lastKnown = end, !lost
		}
		reg = end
	}
	return l
}

func runOrder(t *testing.T, l life, order []frame) []Session {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	e.now = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	ids := map[int]int64{}
	for _, f := range order {
		ts := f.at
		if f.bad {
			ts = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		switch f.kind {
		case "start":
			o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "AB12", MeterStart: f.wh, TS: ts, HasTS: true})
			e.must(err)
			ids[f.tx] = o.ID
		case "read":
			wh := f.wh
			_, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: ids[f.tx], HasTx: true, Samples: []Sample{{TS: ts, HasTS: true, EnergyWh: &wh}}})
			e.must(err)
		default:
			r := "EVDisconnected"
			if f.kind == "prov" {
				r = "PowerLoss"
			}
			e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: ids[f.tx], MeterStop: f.wh, TS: ts, HasTS: true, Reason: r}))
		}
	}
	for i, lost := range l.lost {
		if lost {
			_, err := e.w.Exec(`UPDATE sessions SET lost_at=? WHERE id=?`, ts(e.now), ids[i])
			e.must(err)
			e.must(e.tx(ctx, func(tx *sql.Tx) error { _, err := e.rederive(ctx, tx, ids[i]); return err }))
		}
	}
	all, err := e.All(ctx, SessionFilter{})
	e.must(err)
	sort.Slice(all, func(i, j int) bool { return all[i].StartedAt.Before(all[j].StartedAt) })
	return all
}

func shape(x Session) string {
	p := func(v *int64) any {
		if v == nil {
			return "-"
		}
		return *v
	}
	end := "-"
	if x.StoppedAt != nil {
		end = x.StoppedAt.String()
	}
	return fmt.Sprint(x.State, x.StartedAt, end, p(x.MeterStartWh), p(x.MeterStopWh), p(x.LastMeterWh), x.EnergyWh, x.ReviewReasons, x.StopReason, p(x.GapBeforeWh), x.PersonName)
}

func TestAnyOrderAnyRepetitionSameSessionsAndNoLostEnergy(t *testing.T) {
	seeds, perms := int64(25), 6
	if testing.Short() { // the race detector run: a smaller sample, the full one runs without -short
		seeds, perms = 4, 2
	}
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		l := genLife(rng, time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC))
		var want []Session
		for perm := 0; perm < perms; perm++ {
			fixed := arrival(rng, l.frames)
			got := runOrder(t, l, fixed)
			if want == nil {
				want = got
				checkConservation(t, seed, l, got)
				continue
			}
			if len(got) != len(want) {
				t.Fatalf("seed %d: %d sessions, want %d", seed, len(got), len(want))
			}
			for i := range got {
				if shape(got[i]) != shape(want[i]) {
					t.Fatalf("seed %d perm %d: session %d differs by arrival order:\n got  %s\n want %s", seed, perm, i, shape(got[i]), shape(want[i]))
				}
			}
		}
	}
}

// every Wh between the first start and the end of the last session is on exactly one session or in a reported gap
func checkConservation(t *testing.T, seed int64, l life, ss []Session) {
	var sum, diff int64
	for i, x := range ss {
		if x.MeterStartWh == nil || x.EnergyWh < 0 {
			t.Fatalf("seed %d: %+v", seed, x)
		}
		sum += x.EnergyWh
		if x.GapBeforeWh != nil {
			sum += *x.GapBeforeWh
		}
		if x.LastMeterWh != nil && x.MeterStopWh != nil && *x.LastMeterWh > *x.MeterStopWh+tolerance {
			diff += *x.LastMeterWh - *x.MeterStopWh // flagged lower-stop: visible, not billed
		}
		if i == len(ss)-1 {
			end := *x.MeterStartWh + x.EnergyWh
			if x.State == "active" || x.State == "estimated" || !l.lastKnown {
				continue
			}
			if end+diff != l.endTruth && end != l.endTruth {
				t.Fatalf("seed %d: last session ends at %d, the charger said %d", seed, end, l.endTruth)
			}
		}
	}
	last := ss[len(ss)-1]
	// gaps of up to 100 Wh are meter noise and not reported
	if span := *last.MeterStartWh + last.EnergyWh - *ss[0].MeterStartWh; sum > span || span-sum > tolerance*int64(len(ss)) {
		t.Fatalf("seed %d: payable sessions and their gaps add up to %d Wh, the register moved %d", seed, sum, span)
	}
}

// arrival is the frames in a random order with repeats; a transaction id exists only after its start was answered
func arrival(rng *rand.Rand, frames []frame) []frame {
	order := append([]frame(nil), frames...)
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	for range order {
		if rng.Intn(3) == 0 {
			order = append(order, order[rng.Intn(len(order))])
		}
	}
	seen := map[int]bool{}
	var fixed []frame
	wait := map[int][]frame{}
	for _, f := range order {
		switch {
		case f.kind == "start":
			seen[f.tx] = true
			fixed = append(fixed, f)
			fixed = append(fixed, wait[f.tx]...)
			wait[f.tx] = nil
		case seen[f.tx]:
			fixed = append(fixed, f)
		default:
			wait[f.tx] = append(wait[f.tx], f)
		}
	}
	return fixed
}

// The operator acts between the charger's frames: confirm, correct, ignore, hand the card to someone else, bill, cancel.
// Whatever happens, no Wh is payable twice or beyond what the register moved, every Wh is billed, open, a reported gap or
// ignored, and a confirmed session changes only through a new review.
func TestRandomOperatorActionsKeepInvariants(t *testing.T) {
	seeds := int64(30)
	if testing.Short() {
		seeds = 5
	}
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed * 7919))
		l := genLife(rng, time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC))
		e := newEnv(t)
		anna, ben := e.person("Anna"), e.person("Ben")
		card := e.card("AB12", anna)
		e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
		ids := map[int]int64{}
		confirmed := map[int64]string{}          // shape of a confirmed session
		own := map[int64]int{}                   // frames delivered per session
		ownAt := map[int64]int{}                 // ... when it was confirmed
		disturb, disturbAt := 0, map[int64]int{} // owner changes, ignores and cancellations
		billedJSON := map[int64]string{}
		evCount := map[string]int{}
		txOf := map[int64]int{}
		wrong := map[int64]bool{}   // values the operator guessed
		replays := map[int64]bool{} // sessions of an offline queue that sends charges again, with other timestamps
		var statements []int64
		owner := anna
		fail := func(f string, a ...any) { t.Helper(); t.Fatalf("seed %d: "+f, append([]any{seed}, a...)...) }

		check := func(step string, acted int64) {
			all, err := e.All(ctx, SessionFilter{})
			e.must(err)
			sort.Slice(all, func(i, j int) bool {
				if !all[i].StartedAt.Equal(all[j].StartedAt) {
					return all[i].StartedAt.Before(all[j].StartedAt)
				}
				return all[i].ID < all[j].ID
			})
			var prev, before *Session
			var payable, sum, reach int64 // reach: the highest end counted so far
			var first, last *Session
			for i := range all {
				x := all[i]
				if x.Ignored { // its energy is recorded: it is neither payable nor a gap, but it lies on the register
					if x.MeterStartWh != nil && x.MeterStopWh != nil {
						end := *x.MeterStopWh // a wrong end above the next session's start is not energy of its own
						if i+1 < len(all) && all[i+1].MeterStartWh != nil {
							end = min(end, *all[i+1].MeterStartWh)
						}
						sum += max(0, end-max(*x.MeterStartWh, reach)) // an end the operator guessed may reach into it
						reach = max(reach, end)
						if first == nil {
							first = &all[i]
						}
						last = &all[i]
					}
					continue
				}
				if x.Billable() || x.Billed {
					payable += x.EnergyWh
				}
				neighbour := before // sessions that are not next to each other are compared when a statement is made
				before = &all[i]
				if x.Billable() {
					if prev != nil && prev == neighbour && *prev.MeterStartWh <= *x.MeterStartWh && *prev.MeterStopWh > *x.MeterStartWh+tolerance {
						for _, y := range all {
							t.Logf("%d start=%v meter=%v..%v energy=%d ignored=%v billed=%v review=%v state=%s replay=%v", y.ID, y.StartedAt.Format("15:04:05"), nz(y.MeterStartWh), nz(y.MeterStopWh), y.EnergyWh, y.Ignored, y.Billed, y.ReviewReasons, y.State, replays[y.ID])
						}
						fail("%s: Wh on two billable sessions %d (..%d) and %d (%d..)", step, prev.ID, *prev.MeterStopWh, x.ID, *x.MeterStartWh)
					}
					prev = &all[i]
				}
				if x.Billable() || x.Billed {
					sum += x.EnergyWh
					reach = max(reach, *x.MeterStartWh+x.EnergyWh)
					if x.GapBeforeWh != nil {
						sum += *x.GapBeforeWh
					}
				}
				if x.MeterStartWh != nil && first == nil {
					first = &all[i]
				}
				if x.State != "active" && x.MeterStartWh != nil {
					last = &all[i]
				}
				// a confirmed session stays as it is until a new review is opened
				sh := fmt.Sprint(x.State, x.StartedAt, x.StoppedAt, *x.MeterStartWh, x.EnergyWh, x.PersonName)
				// (a) the charges that follow normally never reopen a confirmed session: only its own frames or an operator action can
				if _, ok := confirmed[x.ID]; ok && !wrong[x.ID] && x.NeedsReview && own[x.ID] == ownAt[x.ID] && disturb == disturbAt[x.ID] {
					fail("%s: session %d was reopened (%v) without a change of its own", step, x.ID, x.ReviewReasons)
				}
				if old, ok := confirmed[x.ID]; ok && x.ID != acted && old != sh && !x.NeedsReview && !x.Billed && x.State != "active" { // a provisional stop followed by readings runs again
					fail("%s: confirmed session %d changed without a review:\n %s\n %s", step, x.ID, old, sh)
				}
				if x.NeedsReview || x.Billed || x.State == "active" {
					delete(confirmed, x.ID)
				} else if e.count(`SELECT count(*) FROM corrections WHERE session_id=? AND reviewed_fp<>''`, x.ID) == 1 {
					if _, ok := confirmed[x.ID]; !ok {
						ownAt[x.ID], disturbAt[x.ID] = own[x.ID], disturb
					}
					confirmed[x.ID] = sh
				}
				// (c) a billed session stays byte for byte as it was billed, until the statement is cancelled
				if x.Billed {
					y := x
					y.RawWh, y.LateEnergyWh, y.GapBeforeWh = 0, nil, nil
					b, _ := json.Marshal(y)
					if old, ok := billedJSON[x.ID]; ok && old != string(b) {
						fail("%s: billed session %d changed:\n %s\n %s", step, x.ID, old, b)
					}
					billedJSON[x.ID] = string(b)
				} else {
					delete(billedJSON, x.ID)
				}
			}
			// (e) no register range is on two statements. Sessions are compared when the register did not restart between them:
			// the newest earlier session that started above this one marks a restart (the same order rule the backend uses).
			var seq []Session
			for _, x := range all {
				if !x.Ignored && x.MeterStartWh != nil && x.MeterStopWh != nil && *x.MeterStartWh > 0 {
					seq = append(seq, x)
				}
			}
			for i, c := range seq {
				if !c.Billed {
					continue
				}
				marker := -1
				for k := i - 1; k >= 0; k-- {
					if *seq[k].MeterStartWh > *c.MeterStartWh {
						marker = k
						break
					}
				}
				for k := marker + 1; k < i; k++ {
					if a := seq[k]; a.Billed && min(*a.MeterStopWh, *c.MeterStopWh)-max(*a.MeterStartWh, *c.MeterStartWh) > tolerance {
						fail("%s: register range on two statements: session %d (%d..%d) and %d (%d..%d)", step, a.ID, *a.MeterStartWh, *a.MeterStopWh, c.ID, *c.MeterStartWh, *c.MeterStopWh)
					}
				}
			}
			// (d) one transaction announces a session's review at most once
			evs, _ := e.ListEvents(ctx, "", nil, nil, 1000)
			now := map[string]int{}
			for _, ev := range evs {
				if ev.Session != nil {
					now[ev.Type+fmt.Sprint(ev.Session.ID)]++
				}
			}
			for k, n := range now {
				if n-evCount[k] > 1 {
					fail("%s: %d events %s in one step", step, n-evCount[k], k)
				}
			}
			evCount = now
			if first != nil && last != nil && len(replays) == 0 { // a charge sent twice is energy the register did not move
				end := *last.MeterStartWh + last.EnergyWh
				if last.Ignored {
					end = *last.MeterStopWh
				}
				span := end - *first.MeterStartWh
				if payable > l.endTruth-l.starts[0] {
					fail("%s: %d Wh payable, the register moved %d", step, payable, l.endTruth-l.starts[0])
				}
				if span > 0 && sum > span+tolerance*int64(len(all)) {
					fail("%s: payable sessions and their gaps add up to %d Wh, the register moved %d", step, sum, span)
				}
			}
		}
		act := func() {
			var id int64
			if len(ids) > 0 {
				for _, v := range ids { // any session, map order is random enough
					id = v
					if rng.Intn(3) == 0 {
						break
					}
				}
			}
			switch rng.Intn(9) {
			case 8: // a stop of a transaction the backend never saw, which the operator then places inside a range
				tx := rng.Intn(len(l.starts))
				if _, ok := ids[tx]; !ok {
					break
				}
				from := l.starts[tx] + rng.Int63n(max(1, l.ends[tx]-l.starts[tx]))
				disturb++
				at := l.startAt[tx].Add(time.Duration(30+rng.Intn(600)) * time.Second)
				e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 900000 + int64(rng.Intn(1000000)), MeterStop: from + 500 + rng.Int63n(3000), TS: at, HasTS: true, UID: "AB12", Reason: "Local"}))
				var o int64
				if e.r.QueryRow(`SELECT id FROM sessions WHERE orphan_key<>'' ORDER BY id DESC LIMIT 1`).Scan(&o) == nil && !replays[o] {
					replays[o] = true
					_ = e.update(o, SessionPatch{MeterStartWh: Opt[int64]{true, i64(from)}, Reviewed: ptr(true)})
				}
			case 7: // the charger sends a charge again, as a new transaction inside a range it reported before
				tx := rng.Intn(len(l.starts))
				if _, ok := ids[tx]; !ok {
					break
				}
				from := l.starts[tx] + rng.Int63n(max(1, l.ends[tx]-l.starts[tx]))
				at := l.startAt[tx].Add(time.Duration(30+rng.Intn(600)) * time.Second)
				disturb++
				o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "AB12", MeterStart: from, TS: at, HasTS: true})
				e.must(err)
				replays[o.ID] = true
				check("replay start", 0)
				e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: o.ID, MeterStop: from + 500 + rng.Int63n(3000), TS: at.Add(time.Minute), HasTS: true, Reason: "EVDisconnected"}))
			case 0:
				_ = e.update(id, SessionPatch{Reviewed: ptr(true)})
			case 1:
				if x := e.session(id); x.MeterStartWh != nil && rng.Intn(2) == 0 {
					v := *x.MeterStartWh + int64(rng.Intn(9000))
					wrong[id] = true // a guess may well reach into the next session
					_ = e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(min(v, l.endTruth))}})
				} else if tx, ok := txOf[id]; ok {
					_ = e.update(id, SessionPatch{MeterStartWh: Opt[int64]{true, i64(l.starts[tx])}, MeterStopWh: Opt[int64]{true, i64(l.ends[tx])}})
				}
			case 2:
				_ = e.ignore(id)
				disturb++
			case 3:
				disturb++
				owner = anna + ben - owner
				e.must(e.UpdateCard(ctx, card, CardPatch{PersonID: &owner}))
			case 4:
				who := anna // either person, in either order: a register range is on one statement whoever it is for
				if rng.Intn(2) == 0 {
					who = ben
				}
				if pv, err := e.PreviewStatement(ctx, who, "2026-12-31"); err == nil && len(pv.Items) > 0 {
					if st, err := e.CreateStatement(ctx, who, "2026-12-31", pv.Hash); err == nil {
						statements = append(statements, st.ID)
					}
				}
			case 5:
				if n := len(statements); n > 0 {
					disturb++
					_ = e.CancelStatement(ctx, statements[n-1])
					statements = statements[:n-1]
				}
			default:
				_ = e.update(id, SessionPatch{Note: ptr("n")})
			}
			check("operator", id)
		}
		for i, f := range arrival(rng, l.frames) {
			ts := f.at
			if f.bad {
				ts = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			switch f.kind {
			case "start":
				o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "AB12", MeterStart: f.wh, TS: ts, HasTS: true})
				e.must(err)
				ids[f.tx], txOf[o.ID] = o.ID, f.tx
			case "read":
				wh := f.wh
				_, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: ids[f.tx], HasTx: true, Samples: []Sample{{TS: ts, HasTS: true, EnergyWh: &wh}}})
				e.must(err)
			default:
				r := "EVDisconnected"
				if f.kind == "prov" {
					r = "PowerLoss"
				}
				e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: ids[f.tx], MeterStop: f.wh, TS: ts, HasTS: true, Reason: r}))
			}
			own[ids[f.tx]]++
			check(fmt.Sprintf("frame %d", i), 0)
			if rng.Intn(2) == 0 {
				act()
			}
		}
		for i, lost := range l.lost {
			if lost {
				_, err := e.w.Exec(`UPDATE sessions SET lost_at=? WHERE id=?`, ts(e.now), ids[i])
				e.must(err)
				e.must(e.tx(ctx, func(tx *sql.Tx) error { _, err := e.rederive(ctx, tx, ids[i]); return err }))
				own[ids[i]]++
				check("lost", 0)
				act()
			}
		}
		// (b) no dead ends: with the actions the UI offers, every session ends up billable or billed and nothing needs attention
		txs := make([]int, 0, len(ids))
		for tx := range ids {
			txs = append(txs, tx)
		}
		sort.Ints(txs)
		fixAll := func() {
			all, err := e.All(ctx, SessionFilter{})
			e.must(err)
			for _, x := range all {
				switch {
				case replays[x.ID] && !x.Ignored && !x.Billed: // the operator ignores what the charger sent twice
					e.must(e.ignore(x.ID))
				case x.Ignored && !replays[x.ID]:
					d, err := e.SessionDetail(ctx, x.ID)
					e.must(err)
					e.must(e.RestoreSession(ctx, x.ID, d.Version))
				}
			}
			for _, tx := range txs {
				id := ids[tx]
				x := e.session(id)
				if r, _, _ := x.Attention(); x.Billed || !r {
					continue
				}
				if e.update(id, SessionPatch{Reviewed: ptr(true)}) == nil {
					continue
				}
				_ = e.update(id, SessionPatch{MeterStartWh: Opt[int64]{true, i64(l.starts[tx])}, MeterStopWh: Opt[int64]{true, i64(l.ends[tx])},
					StartedAt: ptr(l.startAt[tx].Format(time.RFC3339)), StoppedAt: ptr(l.endAt[tx].Format(time.RFC3339)), Reviewed: ptr(true)})
			}
		}
		stuck := func() (string, bool) {
			for _, tx := range txs {
				x := e.session(ids[tx])
				if r, _, _ := x.Attention(); r || x.Ignored || !(x.Billable() || x.Billed) {
					return fmt.Sprintf("session %d %+v", x.ID, x), true
				}
			}
			return "", false
		}
		for round := 0; round < 4; round++ {
			if round == 2 { // a billed session with a wrong end blocks its neighbour: cancel the statements, as the UI offers
				all, _ := e.ListStatements(ctx, 0)
				for _, st := range all {
					if st.Status != "cancelled" {
						e.must(e.CancelStatement(ctx, st.ID))
					}
				}
			}
			fixAll()
		}
		if why, bad := stuck(); bad {
			fail("dead end: %s", why)
		}
	}
}
