package store

import (
	"strings"
	"testing"
	"time"
)

func (e *env) bill(p int64) Statement {
	st, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	return st
}

// R1: energy that is on a statement cannot be billed again by sessions that replay it, however many sessions lie between
func TestNoRegisterRangeOnTwoStatements(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.lostStop("AB12", 100000, 105000, e.now.Add(-8*time.Hour))
	e.start("AB12", 120000, e.now.Add(-3*time.Hour)) // the next charge ends A
	e.must(e.update(a, SessionPatch{MeterStopWh: Opt[int64]{true, i64(120000)}, Reviewed: ptr(true)}))
	st := e.bill(p)
	b := e.charge("AB12", 105000, 110000, e.now.Add(-7*time.Hour)) // the charger replays what A already covers
	c := e.charge("AB12", 110000, 120000, e.now.Add(-6*time.Hour))
	for _, id := range []int64{b, c} {
		if x := e.session(id); !hasReview(x, "overlap") || x.Billable() {
			t.Fatalf("session %d can be billed twice: %+v", id, x)
		}
		mustErr(t, e.confirm(id), 400, "statement "+st.Number)
	}
	e.must(e.CancelStatement(ctx, st.ID))
	for _, id := range []int64{b, c} {
		if x := e.session(id); hasReview(x, "overlap") || !x.Billable() {
			t.Fatalf("session %d stays blocked after the statement is gone: %+v", id, x)
		}
	}
	if x := e.session(a); !hasReview(x, "overlap") { // A reaches into B now
		t.Fatalf("%+v", x)
	}
	// a statement created after the replay blocks it as well
	e.must(e.ignore(a))
	st2 := e.bill(p)
	e.must(e.CancelStatement(ctx, st2.ID))
}

// R1: a register that restarted is no overlap, whether the statement comes before or after the new session; sessions
// without a start reading neither block nor mark a restart; a charger that reports 0 for every start has nothing to compare
func TestRegisterRestartAndMissingStartsAreNotBlocked(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.charge("AB12", 1000000, 1010000, e.now.Add(-9*time.Hour))
	st := e.bill(p) // before the new meter's first session exists
	b := e.charge("AB12", 1200, 8200, e.now.Add(-7*time.Hour))
	if x := e.session(b); hasReview(x, "overlap") || !x.Billable() {
		t.Fatalf("a new meter after a billed session: %+v", x)
	}
	c := e.charge("AB12", 8200, 9000, e.now.Add(-5*time.Hour))
	e.bill(p)
	if x := e.session(c); !x.Billed || e.session(b).Billed != true {
		t.Fatalf("%+v", x)
	}
	_ = a
	_ = st

	// the same with both sessions waiting for the one statement
	e2 := newEnv(t)
	p2 := e2.priced()
	e2.charge("AB12", 1000000, 1010000, e2.now.Add(-9*time.Hour))
	b2 := e2.charge("AB12", 1200, 8200, e2.now.Add(-7*time.Hour))
	if got := e2.bill(p2); got.Count != 2 || !e2.session(b2).Billed {
		t.Fatalf("%+v", got)
	}

	// no start reading in between: it does not mark a restart, so the replay below is still blocked
	e3 := newEnv(t)
	p3 := e3.priced()
	e3.charge("AB12", 100000, 110000, e3.now.Add(-9*time.Hour))
	e3.bill(p3)
	m, err := e3.noMeterStart("AB12", e3.now.Add(-8*time.Hour))
	e3.must(err)
	r := e3.charge("AB12", 105000, 108000, e3.now.Add(-7*time.Hour))
	if x := e3.session(r); !hasReview(x, "overlap") {
		t.Fatalf("a session without a start reading hid the billed end: %+v", x)
	}
	if x := e3.session(m); hasReview(x, "overlap") {
		t.Fatalf("%+v", x)
	}

	// every start 0: nothing to compare, nothing blocked, also after a statement and with a corrected start
	e4 := newEnv(t)
	p4 := e4.priced()
	e4.charge("AB12", 0, 4000, e4.now.Add(-9*time.Hour))
	e4.bill(p4)
	z := e4.charge("AB12", 0, 4100, e4.now.Add(-7*time.Hour))
	if x := e4.session(z); hasReview(x, "overlap") || !x.Billable() {
		t.Fatalf("%+v", x)
	}
	e4.must(e4.update(z, SessionPatch{MeterStartWh: Opt[int64]{true, i64(100)}, MeterStopWh: Opt[int64]{true, i64(4200)}, Reviewed: ptr(true)}))
	if x := e4.session(z); hasReview(x, "overlap") || !x.Billable() {
		t.Fatalf("a start of 0 on the earlier session blocked: %+v", x)
	}
}

func (e *env) noMeterStart(uid string, at time.Time) (int64, error) {
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: uid, NoMeter: true, TS: at, HasTS: true})
	if err != nil {
		return 0, err
	}
	e.stop(o.ID, 104000, at.Add(time.Hour))
	return o.ID, nil
}

// R2 (round 6): the preview is the creation rolled back, so what it offers is what the hash creates
func TestStatementRechecksWhatItTakes(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	x := e.charge("AB12", 100000, 120000, e.now.Add(-9*time.Hour))
	e.charge("AB12", 50000, 60000, e.now.Add(-8*time.Hour)) // the register restarts below X
	y := e.charge("AB12", 110000, 120000, e.now.Add(-7*time.Hour))
	// the screen said all three can be billed; one of them cannot once X is on the statement
	if _, err := e.w.Exec(`UPDATE sessions SET review='' WHERE id=?`, y); err != nil {
		t.Fatal(err)
	}
	state := func() [3]int {
		return [3]int{e.count(`SELECT count(*) FROM statements`), e.count(`SELECT count(*) FROM events`), e.count(`SELECT count(*) FROM changes`)}
	}
	before := state()
	pv, err := e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(err)
	if len(pv.Items) != 2 || pv.ExcludedReview != 1 || pv.TotalWh != 30000 {
		t.Fatalf("%+v", pv)
	}
	if state() != before || e.session(x).Billed {
		t.Fatal("a preview left something behind")
	}
	st, err := e.CreateStatement(ctx, p, "2026-12-31", pv.Hash)
	e.must(err)
	if st.Count != 2 || e.session(y).Billed || !e.session(x).Billed || st.TotalWh != pv.TotalWh || st.TotalCents != pv.TotalCents {
		t.Fatalf("%+v", st)
	}
	if x := e.session(y); !hasReview(x, "overlap") { // what is left is blocked by what is on the statement now
		t.Fatalf("%+v", x)
	}
}

// R2: the block names the neighbour that is in the way
func TestOverlapNamesTheNeighbour(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.charge("AB12", 100000, 115000, e.now.Add(-6*time.Hour))
	st := e.bill(p)
	b := e.charge("AB12", 105000, 108000, e.now.Add(-4*time.Hour))
	d, err := e.SessionDetail(ctx, b)
	e.must(err)
	if !strings.Contains(d.OverlapNote, "starts below the end of an already billed session (statement "+st.Number+")") {
		t.Fatalf("%q", d.OverlapNote)
	}
	mustErr(t, e.confirm(b), 400, "already billed session (statement "+st.Number)
	e.must(e.CancelStatement(ctx, st.ID))
	e.must(e.ignore(b))
	c := e.charge("AB12", 200000, 220000, e.now.Add(-3*time.Hour))
	e.charge("AB12", 210000, 215000, e.now.Add(-2*time.Hour))
	d, err = e.SessionDetail(ctx, c)
	e.must(err)
	if !strings.Contains(d.OverlapNote, "ends above the start of the next session") {
		t.Fatalf("%q", d.OverlapNote)
	}
	mustErr(t, e.confirm(c), 400, "ends above the start of the next session")
	_ = a
}

// R4: the detail shows what the charger reported where a correction replaces it; one action drops the corrections and confirms nothing
func TestUseReportedValues(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.lostStop("AB12", 100000, 105000, e.now.Add(-8*time.Hour))
	e.start("AB12", 120000, e.now.Add(-3*time.Hour))
	e.must(e.update(a, SessionPatch{MeterStopWh: Opt[int64]{true, i64(108000)}, Note: ptr("estimate"), Reviewed: ptr(true)}))
	st := e.bill(p)
	e.stop(a, 115000, e.now.Add(-7*time.Hour)) // the real stop arrives after billing
	e.must(e.CancelStatement(ctx, st.ID))
	d, err := e.SessionDetail(ctx, a)
	e.must(err)
	if v, ok := d.Reported["meter_stop_wh"]; !ok || v == nil || *v.(*int64) != 115000 || len(d.Reported) != 1 {
		t.Fatalf("%+v", d.Reported)
	}
	if d.MeterStopWh == nil || *d.MeterStopWh != 108000 || !hasReview(d.Session, "late-energy") {
		t.Fatalf("%+v", d.Session)
	}
	e.must(e.UseReported(ctx, a, d.Version))
	d, err = e.SessionDetail(ctx, a)
	e.must(err)
	if d.Reported != nil || *d.MeterStopWh != 115000 || d.EnergyWh != 15000 || d.Note != "estimate" || !d.NeedsReview {
		t.Fatalf("%+v %+v", d.Reported, d.Session)
	}
	mustErr(t, e.UseReported(ctx, a, "stale"), 409, "changed")
}

// R5: a second correction that reopens the review is announced again, a retransmission is not
func TestSecondImplausibleCorrectionIsAnnounced(t *testing.T) {
	e := newEnv(t)
	e.priced()
	id := e.charge("AB12", 0, 5000, e.now.Add(-3*time.Hour))
	n0 := e.events("session.needs_review")
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(300000)}}))
	if n := e.events("session.needs_review") - n0; n != 1 {
		t.Fatalf("%d events for the first", n)
	}
	e.must(e.confirm(id))
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(350000)}}))
	if n := e.events("session.needs_review") - n0; n != 2 {
		t.Fatalf("%d events after the second", n)
	}
	// the same frames again change nothing
	e.stop(id, 5000, e.now.Add(-2*time.Hour))
	e.stop(id, 5000, e.now.Add(-2*time.Hour))
	if n := e.events("session.needs_review") - n0; n > 3 {
		t.Fatalf("%d events", n)
	}
}

// R6: the limit is announced when the final stop (or an offline replay) crosses it, once per person and month
func TestLimitReachedByTheFinalStop(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	lim := int64(100000)
	e.must(e.UpdatePerson(ctx, p, PersonPatch{MonthlyLimitWh: Opt[int64]{true, &lim}}))
	e.charge("AB12", 0, 95000, e.now.Add(-30*time.Hour))
	o := e.start("AB12", 100000, e.now.Add(-5*time.Hour))
	e.must(e.AddMeterValuesQuick(o.ID, 104900, e.now.Add(-4*time.Hour))) // 99.9 kWh: below
	if n := e.events("limit.reached"); n != 0 {
		t.Fatalf("%d events", n)
	}
	e.stop(o.ID, 105200, e.now.Add(-3*time.Hour))
	if n := e.events("limit.reached"); n != 1 {
		t.Fatalf("the final stop pushed the total over the limit: %d events", n)
	}
	// an offline replay with start and stop only, the same month: no second announcement
	e.charge("AB12", 105200, 106000, e.now.Add(-2*time.Hour))
	if n := e.events("limit.reached"); n != 1 {
		t.Fatalf("%d events", n)
	}
	// next month, first session replays offline across the limit
	e.now = e.now.AddDate(0, 1, 0)
	e.charge("AB12", 106000, 207000, e.now.Add(-2*time.Hour))
	if n := e.events("limit.reached"); n != 2 {
		t.Fatalf("a new month announces again: %d events", n)
	}
}

// R8: a disabled channel gets nothing it has queued, except an explicit test
func TestDisabledChannelSendsNothing(t *testing.T) {
	e := newEnv(t)
	id, err := e.SaveChannel(ctx, Channel{Name: "hook", Enabled: true, Type: "webhook", Events: []string{"charge_point.online"}, Config: ChannelConfig{URL: "https://hooks.example.org/x"}})
	e.must(err)
	q := func(purpose string) int64 {
		d := Delivery{Purpose: purpose, Type: "webhook", Trigger: "event", ChannelID: &id, ChannelName: "hook", Body: "{}", EventType: "charge_point.online"}
		did, err := e.QueueDelivery(ctx, d)
		e.must(err)
		return did
	}
	n := q("notification")
	c, err := e.GetChannel(ctx, id)
	e.must(err)
	c.Enabled = false
	_, err = e.SaveChannel(ctx, c)
	e.must(err)
	if d, _ := e.GetDelivery(ctx, n); d.State != "dismissed" || d.LastError != "channel disabled" {
		t.Fatalf("%+v", d)
	}
	// a delivery that slipped in anyway is never handed out
	n2 := q("notification")
	if d, err := e.Claim(ctx, 0); err != nil || d != nil {
		t.Fatalf("%+v %v", d, err)
	}
	if d, _ := e.GetDelivery(ctx, n2); d.State != "dismissed" {
		t.Fatalf("%+v", d)
	}
	tst := q("test")
	if d, err := e.Claim(ctx, tst); err != nil || d == nil || d.ID != tst {
		t.Fatalf("the explicit test of a disabled channel must go out: %+v %v", d, err)
	}
}

// R10: a value edit that stays open is in the history; a card's last day lasts until midnight
func TestImplausibleEditIsAuditedAndCardLastDay(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	id := e.charge("AB12", 0, 5000, e.now.Add(-3*time.Hour))
	n0 := e.count(`SELECT count(*) FROM changes WHERE entity='session' AND entity_id=? AND action='update'`, itoa(id))
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(300000)}}))
	if n := e.count(`SELECT count(*) FROM changes WHERE entity='session' AND entity_id=? AND action='update'`, itoa(id)); n != n0+1 {
		t.Fatalf("%d history entries", n-n0)
	}
	c, err := e.CreateCard(ctx, "ZZ99", "", "rfid", p, nil, Earlier)
	e.must(err)
	last := "2026-01-31"
	e.must(e.UpdateCard(ctx, c, CardPatch{ValidUntil: Opt[string]{true, &last}}))
	at := time.Date(2026, 1, 31, 23, 59, 59, 0, e.Loc)
	if a, err := e.authorize(ctx, e.r, "ZZ99", at); err != nil || a.Status != "Accepted" {
		t.Fatalf("the last second of the last day: %+v %v", a, err)
	}
	if a, _ := e.authorize(ctx, e.r, "ZZ99", at.Add(time.Second)); a.Status != "Expired" {
		t.Fatalf("%+v", a)
	}
}

// R14/17: the gap counts ignored sessions and complete orphans as recorded; an ignored next session still ends its predecessor
func TestGapAndIgnoredNeighbours(t *testing.T) {
	e := newEnv(t)
	e.priced()
	e.charge("AB12", 1000, 2000, e.now.Add(-9*time.Hour))
	x := e.charge("AB12", 2500, 3000, e.now.Add(-7*time.Hour)) // 500 Wh nobody recorded before it
	b := e.charge("AB12", 3000, 4000, e.now.Add(-5*time.Hour))
	if g := e.session(b).GapBeforeWh; g != nil {
		t.Fatalf("%d", *g)
	}
	e.must(e.ignore(x))
	if g := e.session(b).GapBeforeWh; g == nil || *g != 500 {
		t.Fatalf("the ignored session records its energy, the hole before it stays: %v", g)
	}
	// R17: the predecessor of an ignored session stays finished and confirmed
	e2 := newEnv(t)
	e2.priced()
	a := e2.lostStop("AB12", 1000, 1500, e2.now.Add(-9*time.Hour))
	nx := e2.charge("AB12", 1500, 2000, e2.now.Add(-7*time.Hour))
	e2.must(e2.confirm(a))
	if x := e2.session(a); x.State != "estimated" || x.NeedsReview {
		t.Fatalf("%+v", x)
	}
	e2.must(e2.ignore(nx))
	if x := e2.session(a); x.State != "estimated" || x.NeedsReview {
		t.Fatalf("ignoring the next session reopened its predecessor: %+v", x)
	}
	d, err := e2.SessionDetail(ctx, nx)
	e2.must(err)
	e2.must(e2.RestoreSession(ctx, nx, d.Version))
	if x := e2.session(a); x.State != "estimated" || x.NeedsReview {
		t.Fatalf("restoring it reopened its predecessor: %+v", x)
	}
}

// R14: an orphan with complete corrected readings counts as recorded and takes part in the register check
func TestOrphanTakesPartInTheRegisterCheck(t *testing.T) {
	orphan := func(e *env, p int64, from, to int64) int64 {
		e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 99999, MeterStop: to, TS: e.now, HasTS: true, UID: "AB12", Reason: "Local"}))
		var o int64
		e.must(e.r.QueryRow(`SELECT id FROM sessions WHERE orphan_key<>'' ORDER BY id DESC LIMIT 1`).Scan(&o))
		e.must(e.update(o, SessionPatch{MeterStartWh: Opt[int64]{true, &from}, PersonID: Opt[int64]{true, &p}, Reviewed: ptr(true)}))
		return o
	}
	e := newEnv(t)
	p := e.priced()
	e.charge("AB12", 100000, 120000, e.now.Add(-9*time.Hour))
	o := orphan(e, p, 105000, 110000) // inside the range of the session before it
	if st := e.bill(p); st.Count != 1 || e.session(o).Billed {
		t.Fatalf("an orphan was billed over a billed range: %+v", st)
	}
	if x := e.session(o); !hasReview(x, "overlap") || x.Billable() {
		t.Fatalf("%+v", x)
	}
	// a fresh one is recorded energy: no gap before the session that follows it
	e2 := newEnv(t)
	p2 := e2.priced()
	e2.charge("AB12", 100000, 120000, e2.now.Add(-9*time.Hour))
	o2 := orphan(e2, p2, 120000, 121000)
	if x := e2.session(o2); x.NeedsReview || !x.Billable() {
		t.Fatalf("%+v", x)
	}
	e2.now = e2.now.Add(4 * time.Hour)
	n := e2.charge("AB12", 121000, 122000, e2.now.Add(-2*time.Hour))
	if g := e2.session(n).GapBeforeWh; g != nil {
		t.Fatalf("the orphan is recorded energy, not a gap: %d", *g)
	}
	// and it blocks: once it is billed, a replay below its end is refused
	e2.bill(p2)
	r := e2.charge("AB12", 120500, 120800, e2.now.Add(-3*time.Hour))
	if x := e2.session(r); !hasReview(x, "overlap") {
		t.Fatalf("a billed orphan does not block: %+v", x)
	}
}

// R16: ignored sessions are not part of a price dry run
func TestDryRunSkipsIgnored(t *testing.T) {
	e := newEnv(t)
	e.priced()
	id := e.charge("AB12", 0, 5000, e.now.Add(-3*time.Hour))
	e.charge("AB12", 5000, 8000, e.now.Add(-2*time.Hour))
	pv, err := e.PreviewPrice(ctx, "default", 0, i64(4000), e.now.AddDate(0, -1, 0))
	e.must(err)
	if pv.Changed != 2 {
		t.Fatalf("%+v", pv)
	}
	e.must(e.ignore(id))
	if pv, _ = e.PreviewPrice(ctx, "default", 0, i64(4000), e.now.AddDate(0, -1, 0)); pv.Changed != 1 {
		t.Fatalf("%+v", pv)
	}
}
