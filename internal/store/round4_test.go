package store

import (
	"database/sql"
	"testing"
	"time"
)

func (e *env) must0i(id int64, err error) int64 {
	e.must(err)
	return id
}

func (e *env) confirm(id int64) error { return e.update(id, SessionPatch{Reviewed: ptr(true)}) }

// estimated session: started at wh, readings up to last, then the next session opens (the stop was lost)
func (e *env) lostStop(uid string, from, last int64, at time.Time) int64 {
	o := e.start(uid, from, at)
	e.must(e.AddMeterValuesQuick(o.ID, last, at.Add(10*time.Minute)))
	return o.ID
}

func (e *env) markLost(id int64) {
	_, err := e.w.Exec(`UPDATE sessions SET lost_at=? WHERE id=?`, ts(e.now), id)
	e.must(err)
	e.must(e.tx(ctx, func(tx *sql.Tx) error { _, err := e.rederive(ctx, tx, id); return err }))
}

// R2: a normal following charge never reopens or blocks a confirmed session
func TestFollowingChargeKeepsConfirmedSession(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.lostStop("AB12", 1000000, 1010000, e.now.Add(-5*time.Hour))
	e.markLost(a)
	if x := e.session(a); x.State != "estimated" || !x.NeedsReview {
		t.Fatalf("%+v", x)
	}
	e.must(e.confirm(a))
	before := e.events("session.needs_review")
	b := e.start("AB12", 1010000, e.now.Add(-3*time.Hour)).ID // the next charge starts where A's last reading was
	e.stop(b, 1017000, e.now.Add(-2*time.Hour))
	e.charge("AB12", 1017000, 1020000, e.now.Add(-time.Hour))
	if x := e.session(a); x.NeedsReview || !x.Billable() || x.EnergyWh != 10000 {
		t.Fatalf("%+v", x)
	}
	if n := e.events("session.needs_review") - before; n != 0 {
		t.Fatalf("%d events for a normal following charge", n)
	}
}

// R2: a register that restarts (0) or counts per transaction gives no boundary and no overlap
func TestRestartedRegisterIsNoBoundary(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.charge("AB12", 1000000, 1010000, e.now.Add(-5*time.Hour))
	e.charge("AB12", 0, 7000, e.now.Add(-3*time.Hour))
	if x := e.session(a); x.NeedsReview || !x.Billable() || x.EnergyWh != 10000 {
		t.Fatalf("%+v", x)
	}
	// a restart to a small, non-zero value is no boundary either
	c := e.lostStop("AB12", 3000000, 3004000, e.now.Add(-2*time.Hour-30*time.Minute))
	e.charge("AB12", 5000, 8000, e.now.Add(-2*time.Hour))
	if x := e.session(c); x.EnergyWh != 4000 || hasReview(x, "overlap") {
		t.Fatalf("%+v", x)
	}
	// a lost stop keeps its energy when the next session restarts the register
	l := e.lostStop("AB12", 2000000, 2005000, e.now.Add(-2*time.Hour))
	e.charge("AB12", 0, 3000, e.now.Add(-time.Hour))
	if x := e.session(l); x.EnergyWh != 5000 || hasReview(x, "overlap") || hasReview(x, "extended") {
		t.Fatalf("%+v", x)
	}
}

// R2: a charger that reports 0 at every start gives normal, billable sessions
func TestPerTransactionRegisterIsBillable(t *testing.T) {
	e := newEnv(t)
	e.priced()
	var ids []int64
	for i := 0; i < 5; i++ {
		ids = append(ids, e.charge("AB12", 0, int64(4000+i*100), e.now.Add(time.Duration(-10+2*i)*time.Hour)))
	}
	for _, id := range ids {
		if x := e.session(id); x.NeedsReview || !x.Billable() {
			t.Fatalf("%+v", x)
		}
	}
}

// R2: equal starts are an ordinary review a confirmation closes, a lower start a hard block
func TestEqualStartsConfirmable(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.charge("AB12", 1000, 5000, e.now.Add(-5*time.Hour))
	e.charge("AB12", 1000, 1500, e.now.Add(-3*time.Hour))
	if x := e.session(a); !hasReview(x, "overlap") {
		t.Fatalf("%+v", x)
	}
	e.must(e.confirm(a))
	if x := e.session(a); x.NeedsReview {
		t.Fatalf("%+v", x)
	}
	c := e.charge("AB12", 200, 9000, e.now.Add(-6*time.Hour)) // starts below, ends above the next one
	if !hasReview(e.session(c), "overlap") {
		t.Fatal("no overlap")
	}
	mustErr(t, e.confirm(c), 400, "next session")
}

// R3: a session that starts below the frozen end of a billed predecessor is blocked until the statement is cancelled
func TestBilledPredecessorBlocks(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.charge("AB12", 100000, 105000, e.now.Add(-6*time.Hour))
	e.must(e.update(a, SessionPatch{MeterStopWh: Opt[int64]{true, i64(115000)}, Reviewed: ptr(true)})) // the lost stop was corrected
	st, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	b := e.charge("AB12", 105000, 115000, e.now.Add(-4*time.Hour)) // the replayed charge
	x := e.session(b)
	if !x.NeedsReview || !hasReview(x, "overlap") {
		t.Fatalf("%+v", x)
	}
	if r, _, _ := x.Attention(); !r || x.Billable() {
		t.Fatalf("%+v", x)
	}
	mustErr(t, e.confirm(b), 400, "billed session (statement")
	e.must(e.CancelStatement(ctx, st.ID))
	if x := e.session(a); !hasReview(x, "overlap") { // now the corrected end is what blocks, on the older session
		t.Fatalf("a session cannot be billed twice: %+v", x)
	}
	if x := e.session(b); hasReview(x, "overlap") {
		t.Fatalf("the blocked session was not derived again: %+v", x)
	}
}

// R4: an edit that yields an implausible total never closes the review, a confirmation afterwards does
func TestImplausibleEditStaysOpen(t *testing.T) {
	e := newEnv(t)
	e.priced()
	id := e.charge("AB12", 0, 5000, e.now.Add(-3*time.Hour))
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(300000)}, Reviewed: ptr(true)}))
	x := e.session(id)
	if !x.NeedsReview || !hasReview(x, "implausible") || x.Billable() {
		t.Fatalf("%+v", x)
	}
	e.must(e.confirm(id))
	if x := e.session(id); x.NeedsReview || !x.Billable() {
		t.Fatalf("%+v", x)
	}
	// the same when an earlier confirmation exists
	id2 := e.charge("AB12", 300000, 305000, e.now.Add(-2*time.Hour))
	e.must(e.confirm(id2))
	e.must(e.update(id2, SessionPatch{MeterStopWh: Opt[int64]{true, i64(600000)}}))
	if x := e.session(id2); !x.NeedsReview || !hasReview(x, "implausible") {
		t.Fatalf("%+v", x)
	}
}

// R5: the version covers the price that is shown
func TestVersionCoversPrice(t *testing.T) {
	e := newEnv(t)
	e.priced()
	id := e.charge("AB12", 0, 5000, e.now.Add(-3*time.Hour))
	d, err := e.SessionDetail(ctx, id)
	e.must(err)
	e.price("default", 0, i64(4000), e.now.Add(-4*time.Hour))
	mustErr(t, e.UpdateSession(ctx, id, SessionPatch{Version: d.Version, Reviewed: ptr(true)}), 409, "changed")
}

// R6/C-P2-3: a correction that moves a confirmed session to another owner sends no event for the state it passes through
func TestCorrectionSendsNoIntermediateEvent(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.person("Alice"), e.person("Bob")
	card := e.card("TAG", alice)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	e.must(e.UpdateCard(ctx, card, CardPatch{PersonID: &bob})) // Bob from noon
	e.now = e.now.Add(30 * time.Minute)
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "TAG", MeterStart: 1000, TS: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC), HasTS: true})
	e.must(err)
	e.stop(o.ID, 2000, e.now.Add(time.Hour))
	e.must(e.confirm(o.ID))
	before := e.events("session.needs_review")
	e.must(e.update(o.ID, SessionPatch{StartedAt: ptr("2026-03-10T11:00:00Z"), Reviewed: ptr(true)})) // before the hand-over: Alice
	if x := e.session(o.ID); x.PersonName != "Alice" || x.NeedsReview {
		t.Fatalf("%+v", x)
	}
	if n := e.events("session.needs_review") - before; n != 0 {
		t.Fatalf("%d events", n)
	}
}

// R1: a billed session is frozen; late energy is recorded once and cancelling derives it again
func TestBilledSessionFrozen(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.lostStop("AB12", 1000, 2000, e.now.Add(-6*time.Hour))
	e.start("AB12", 2000, e.now.Add(-5*time.Hour))
	e.must(e.confirm(a))
	st, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	frozen := e.session(a)
	before := e.events("session.needs_review")
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: a, MeterStop: 2400, TS: e.now.Add(-5 * time.Hour), HasTS: true}))
	x := e.session(a)
	if x.EnergyWh != frozen.EnergyWh || x.State != frozen.State || x.NeedsReview || x.LateEnergyWh == nil || *x.LateEnergyWh != 400 || *x.MeterStopWh != *frozen.MeterStopWh {
		t.Fatalf("%+v", x)
	}
	if n := e.events("session.needs_review") - before; n != 1 {
		t.Fatalf("%d events", n)
	}
	e.must(e.CancelStatement(ctx, st.ID))
	if x := e.session(a); x.EnergyWh != 1400 || !hasReview(x, "late-energy") {
		t.Fatalf("%+v", x)
	}
}

// R1/C-P2-5: a corrected start serves as baseline for the late energy
func TestLateEnergyWithCorrectedStart(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "AB12", NoMeter: true, TS: e.now.Add(-5 * time.Hour), HasTS: true})
	e.must(err)
	e.stop(o.ID, 3000, e.now.Add(-4*time.Hour))
	e.must(e.update(o.ID, SessionPatch{MeterStartWh: Opt[int64]{true, i64(1000)}, Reviewed: ptr(true)}))
	_, err = e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	e.must(e.AddMeterValuesQuick(o.ID, 3500, e.now.Add(-3*time.Hour)))
	if x := e.session(o.ID); x.EnergyWh != 2000 || x.LateEnergyWh == nil || *x.LateEnergyWh != 500 {
		t.Fatalf("%+v", x)
	}
}

// R7: any finished session can be ignored and restored; an ignored one takes no edits
func TestIgnoreAndRestore(t *testing.T) {
	e := newEnv(t)
	e.priced()
	id := e.charge("AB12", 0, 5000, e.now.Add(-3*time.Hour))
	e.must(e.ignore(id))
	if x := e.session(id); !x.Ignored || x.NeedsReview {
		t.Fatalf("%+v", x)
	}
	mustErr(t, e.update(id, SessionPatch{Reviewed: ptr(true)}), 409, "Restore")
	d, _ := e.SessionDetail(ctx, id)
	e.must(e.RestoreSession(ctx, id, d.Version))
	if x := e.session(id); x.Ignored || !x.Billable() {
		t.Fatalf("%+v", x)
	}
	d, _ = e.SessionDetail(ctx, id)
	mustErr(t, e.RestoreSession(ctx, id, d.Version), 409, "not ignored")
}

// R8: the card is found by uid, also when it is created after the session
func TestCardPriceByUIDForEarlierSession(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	id := e.charge("NEW1", 0, 5000, e.now.Add(-3*time.Hour))
	cid := e.must0i(e.CreateCard(ctx, "NEW1", "", "rfid", p, nil, Earlier)) // the card is created after the session
	e.price("card", cid, i64(2000), e.now.AddDate(-1, 0, 0))
	if x := e.session(id); x.PriceSource != "card" || x.CardID == nil || *x.CardID != cid || x.CardLabel != "NEW1" {
		t.Fatalf("%+v", x)
	}
}

// R10: negative corrections are refused
func TestNegativeCorrectionRefused(t *testing.T) {
	e := newEnv(t)
	e.priced()
	id := e.charge("AB12", 0, 5000, e.now.Add(-3*time.Hour))
	mustErr(t, e.update(id, SessionPatch{MeterStartWh: Opt[int64]{true, i64(-5)}}), 400, "negative")
}

// R10: a merged reading advances received_at only if it changed a value
func TestMergedReadingReceivedAt(t *testing.T) {
	e := newEnv(t)
	e.priced()
	o := e.start("AB12", 0, e.now)
	at := e.now.Add(time.Minute)
	e.must(e.AddMeterValuesQuick(o.ID, 100, at))
	e.now = e.now.Add(time.Hour)
	e.must(e.AddMeterValuesQuick(o.ID, 100, at))
	var got string
	e.must(e.r.QueryRow(`SELECT received_at FROM meter_values WHERE session_id=?`, o.ID).Scan(&got))
	if got != ts(e.now.Add(-time.Hour)) {
		t.Fatalf("identical retransmission moved received_at to %s", got)
	}
	e.must(e.AddMeterValuesQuick(o.ID, 200, at))
	e.must(e.r.QueryRow(`SELECT received_at FROM meter_values WHERE session_id=?`, o.ID).Scan(&got))
	if got != ts(e.now) {
		t.Fatalf("a changed value kept received_at %s", got)
	}
}

// R10: an archived card never gets an open ownership interval
func TestArchivedCardStaysClosed(t *testing.T) {
	e := newEnv(t)
	a, b := e.person("Alice"), e.person("Bob")
	c := e.card("TAG", a)
	e.must(e.UpdateCard(ctx, c, CardPatch{Archived: ptr(true)}))
	e.must(e.UpdateCard(ctx, c, CardPatch{PersonID: &b}))
	if n := e.count(`SELECT count(*) FROM card_owners WHERE uid='TAG' AND until_at IS NULL`); n != 0 {
		t.Fatalf("%d open intervals", n)
	}
}

// R9: a charger that stays away for 7 days loses its open sessions; one that keeps talking does not
func TestOfflineChargerSessionsAreSwept(t *testing.T) {
	e := newEnv(t)
	e.priced()
	e.must(e.Seen(ctx, "CP1", "x"))
	a := e.lostStop("AB12", 1000, 1500, e.now)
	// connected for 8 days, nothing about the session, but the charger keeps being heard
	for i := 0; i < 8*24; i++ {
		e.now = e.now.Add(time.Hour)
		e.Touch(ctx, "CP1")
	}
	if n, _ := e.SweepLostStops(ctx); n != 0 || e.session(a).State != "active" {
		t.Fatalf("swept a connected charger: %d", n)
	}
	e.Disconnected(ctx, "CP1")
	e.now = e.now.Add(6 * 24 * time.Hour)
	if n, _ := e.SweepLostStops(ctx); n != 0 {
		t.Fatal("swept after 6 days")
	}
	e.must(e.Close())
	s2, err := Open(e.dir, e.Loc) // the backend was restarted in between
	e.must(err)
	defer s2.Close()
	s2.Now = func() time.Time { return e.now }
	e.now = e.now.Add(25 * time.Hour)
	if n, _ := s2.SweepLostStops(ctx); n != 1 {
		t.Fatalf("not swept: %d", n)
	}
	if x, _ := s2.GetSession(ctx, a); x.State != "estimated" || !x.NeedsReview || x.EnergyWh != 500 {
		t.Fatalf("%+v", x)
	}
}
