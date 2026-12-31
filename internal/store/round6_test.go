package store

import (
	"strings"
	"testing"
	"time"
)

// an orphan inside A's range and A billed first: the orphan must not be billable afterwards, and the other way round
func TestOrphanInsideBilledRange(t *testing.T) {
	for _, orphanFirst := range []bool{false, true} {
		e := newEnv(t)
		p := e.priced()
		q := e.person("Second")
		e.card("CD34", q)
		a := e.lostStop("AB12", 100000, 119000, e.now.Add(-9*time.Hour))
		e.now = e.now.Add(3 * time.Hour)
		e.start("AB12", 120000, e.now.Add(-30*time.Minute))
		e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 99999, MeterStop: 120000, TS: e.now.Add(-time.Hour), HasTS: true, UID: "CD34", Reason: "Local"}))
		var o int64
		e.must(e.r.QueryRow(`SELECT id FROM sessions WHERE orphan_key<>''`).Scan(&o))
		from := int64(110000)
		e.must(e.update(o, SessionPatch{MeterStartWh: Opt[int64]{true, &from}, Reviewed: ptr(true)}))
		e.must(e.update(a, SessionPatch{MeterStopWh: Opt[int64]{true, i64(120000)}, Reviewed: ptr(true)}))
		first, second, firstP := a, o, p
		if orphanFirst {
			first, second, firstP = o, a, q
		}
		st := e.bill(firstP)
		if st.Count != 1 || !e.session(first).Billed {
			t.Fatalf("orphanFirst=%v: %+v", orphanFirst, st)
		}
		x := e.session(second)
		if !hasReview(x, "overlap") || x.Billable() {
			t.Fatalf("orphanFirst=%v: the second one is billable: %+v", orphanFirst, x)
		}
	}
}

// A 100-110 and B 100-120 start at the same reading: whichever is billed first, the other one is blocked and names it
func TestEqualStartsBilledInEitherOrder(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.charge("AB12", 100000, 110000, e.now.Add(-9*time.Hour))
	b := e.charge("AB12", 100000, 120000, e.now.Add(-7*time.Hour))
	e.must(e.confirm(b)) // B alone is ready: billed first
	st := e.bill(p)
	if st.Count != 1 || !e.session(b).Billed {
		t.Fatalf("%+v", st)
	}
	err := e.confirm(a)
	mustErr(t, err, 400, "ends above the start of an already billed session")

	e = newEnv(t) // both ready: the older one is taken, the preview says so and creating with its hash works
	p = e.priced()
	a = e.charge("AB12", 100000, 110000, e.now.Add(-9*time.Hour))
	b = e.charge("AB12", 100000, 120000, e.now.Add(-7*time.Hour))
	e.must(e.confirm(a))
	e.must(e.confirm(b))
	pv, err := e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(err)
	if len(pv.Items) != 1 || pv.ExcludedReview != 1 || pv.Items[0].SessionID != a {
		t.Fatalf("%+v", pv)
	}
	_, err = e.CreateStatement(ctx, p, "2026-12-31", pv.Hash)
	e.must(err)
	d, _ := e.SessionDetail(ctx, b)
	if e.session(b).Billable() || d.OverlapNote == "" {
		t.Fatalf("%+v", d)
	}
}

// B has no start reading and says nothing; D inside A's range is billed: A can no longer end above D's start
func TestLaterBilledBehindAGap(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.lostStop("AB12", 100000, 105000, e.now.Add(-9*time.Hour))
	_, err := e.noMeterStart("AB12", e.now.Add(-8*time.Hour))
	e.must(err)
	e.charge("AB12", 105000, 120000, e.now.Add(-5*time.Hour))
	e.bill(p)
	err = e.update(a, SessionPatch{MeterStopWh: Opt[int64]{true, i64(120000)}, Reviewed: ptr(true)})
	if err == nil && e.session(a).Billable() {
		t.Fatalf("billable: %+v", e.session(a))
	}
}

// R4: a charge that ran offline never changed the status, the replayed Available is the only sign that it ended
func TestOfflineChargeIsClosedByTheReplayedStatus(t *testing.T) {
	e := newEnv(t)
	e.must(e.SetStatus(ctx, "CP1", StatusIn{Connector: 1, Status: "Available"})) // idle for a while
	base := e.now
	e.now = base.Add(time.Hour)
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "X1", MeterStart: 100, TS: base.Add(10 * time.Minute), HasTS: true})
	e.must(err)
	a := o.ID
	e.must(e.SetStatus(ctx, "CP1", StatusIn{Connector: 1, Status: "Available", TS: base.Add(40 * time.Minute), HasTS: true}))
	if n, _ := e.SweepLostStops(ctx); n != 0 {
		t.Fatal("swept at once")
	}
	e.now = e.now.Add(11 * time.Minute)
	if n, _ := e.SweepLostStops(ctx); n != 1 || e.session(a).State != "estimated" {
		t.Fatalf("not closed: %+v", e.session(a))
	}

	// an Available that is older than the start closes nothing
	e = newEnv(t)
	e.must(e.SetStatus(ctx, "CP1", StatusIn{Connector: 1, Status: "Available"}))
	base = e.now
	e.now = base.Add(time.Hour)
	o, err = e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "X1", MeterStart: 100, TS: base.Add(10 * time.Minute), HasTS: true})
	e.must(err)
	e.now = e.now.Add(3 * time.Hour)
	if n, _ := e.SweepLostStops(ctx); n != 0 || e.session(o.ID).State != "active" {
		t.Fatal("closed by an older status")
	}
}

// R5: a session that began before midnight is stopped for the month it began in, also after midnight
func TestLimitStopUsesTheMonthOfTheSession(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	lim := int64(10000)
	e.must(e.UpdatePerson(ctx, p, PersonPatch{MonthlyLimitWh: Opt[int64]{true, &lim}}))
	e.now = time.Date(2026, 12, 31, 23, 30, 0, 0, e.Loc)
	o := e.start("AB12", 100000, e.now)
	e.now = time.Date(2027, 1, 1, 0, 20, 0, 0, e.Loc)
	wh := int64(111000)
	out, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: o.ID, HasTx: true, Samples: []Sample{{TS: e.now, HasTS: true, EnergyWh: &wh}}})
	e.must(err)
	if !out.RemoteStop || !out.LimitHit {
		t.Fatalf("december's limit was reached by a december session: %+v", out)
	}
	if n := e.events("limit.reached"); n != 1 {
		t.Fatalf("%d events", n)
	}
	evs, _ := e.ListEvents(ctx, "limit.reached", nil, nil, 5)
	if len(evs) != 1 || !strings.Contains(evs[0].summarize("Garage", Currencies[0]), "being stopped") {
		t.Fatalf("%+v", evs)
	}
	e.stop(o.ID, 111500, e.now.Add(time.Minute))
	e.charge("AB12", 111500, 111600, e.now.Add(2*time.Minute)) // January: the limit of December does not count
	if n := e.events("limit.reached"); n != 1 {
		t.Fatalf("%d events", n)
	}
}

// a replayed reading crossing the limit: the event is as old as the reading and does not promise a stop
func TestLimitReachedByAReplayedReading(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	lim := int64(10000)
	e.must(e.UpdatePerson(ctx, p, PersonPatch{MonthlyLimitWh: Opt[int64]{true, &lim}}))
	o := e.start("AB12", 100000, e.now.Add(-3*time.Hour))
	at := e.now.Add(-2 * time.Hour)
	wh := int64(111000)
	_, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: o.ID, HasTx: true, Samples: []Sample{{TS: at, HasTS: true, EnergyWh: &wh}}})
	e.must(err)
	evs, _ := e.ListEvents(ctx, "limit.reached", nil, nil, 5)
	if len(evs) != 1 || !evs[0].Late || !evs[0].OccurredAt.Equal(at.Truncate(time.Second)) || strings.Contains(evs[0].Summary, "being stopped") {
		t.Fatalf("%+v", evs)
	}
}

// the same event for a session that is over says only that the limit is reached
func TestLimitTextOfAFinishedSession(t *testing.T) {
	end := time.Now()
	ev := Event{Type: "limit.reached", Person: "Anna", Session: &EvSession{End: &end}}
	if s := ev.summarize("Garage", Currencies[0]); strings.Contains(s, "stopped") {
		t.Fatal(s)
	}
}

// R6: a card's name belongs to the period it was given in
func TestCardLabelBelongsToTheOwnershipPeriod(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.person("Alice"), e.person("Bob")
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	c := e.card("AB12", alice)
	e.must(e.UpdateCard(ctx, c, CardPatch{Label: ptr("Alice fob")}))
	a := e.charge("AB12", 100000, 101000, e.now.Add(-5*time.Hour))
	e.now = e.now.Add(time.Hour)
	e.must(e.UpdateCard(ctx, c, CardPatch{PersonID: &bob, Label: ptr("Bob fob")}))
	e.now = e.now.Add(time.Hour)
	b := e.charge("AB12", 101000, 102000, e.now.Add(-time.Minute))
	if x := e.session(a); x.CardLabel != "Alice fob" {
		t.Fatalf("Alice's session shows %q", x.CardLabel)
	}
	if x := e.session(b); x.CardLabel != "Bob fob" {
		t.Fatalf("Bob's session shows %q", x.CardLabel)
	}
	st := e.bill(alice)
	if len(st.Items) != 1 || st.Items[0].CardLabel != "Alice fob" {
		t.Fatalf("%+v", st.Items)
	}
	e.must(e.UpdateCard(ctx, c, CardPatch{Label: ptr("Renamed")})) // only the open period is renamed
	if x := e.session(b); x.CardLabel != "Renamed" {
		t.Fatalf("Bob's unbilled session shows %q", x.CardLabel)
	}
	if x := e.session(a); x.CardLabel != "Alice fob" {
		t.Fatalf("Alice's session shows %q", x.CardLabel)
	}
}

// R7: the gap is announced whenever it appears, not only when the session starts
func TestGapAnnouncedWhenALaterStopCreatesIt(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.start("AB12", 100000, e.now.Add(-5*time.Hour))
	e.stop(a.ID, 110000, e.now.Add(-4*time.Hour))
	b := e.start("AB12", 110000, e.now.Add(-3*time.Hour))
	if n := e.events("energy.unattributed"); n != 0 {
		t.Fatalf("%d events without a gap", n)
	}
	// the charger sends the stop of the first one again, with the reading it really had
	e.stop(a.ID, 104000, e.now.Add(-4*time.Hour+time.Second))
	x := e.session(b.ID)
	if x.GapBeforeWh == nil || *x.GapBeforeWh < 5000 {
		t.Fatalf("no gap: %+v", x)
	}
	if n := e.events("energy.unattributed"); n != 1 {
		t.Fatalf("%d events", n)
	}
}

// the operator who causes a gap is looking at it
func TestNoGapEventForAnOperatorsEdit(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.charge("AB12", 100000, 110000, e.now.Add(-5*time.Hour))
	e.charge("AB12", 110000, 120000, e.now.Add(-3*time.Hour))
	e.must(e.update(a, SessionPatch{MeterStopWh: Opt[int64]{true, i64(104000)}, Reviewed: ptr(true)}))
	if n := e.events("energy.unattributed"); n != 0 {
		t.Fatalf("%d events", n)
	}
}

// R8: the text of a statement email that was being sent while the statement changed is not kept over a restart
func TestRecoverSendingClearsAStaleStatementEmail(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	e.charge("AB12", 100000, 110000, e.now.Add(-9*time.Hour))
	st := e.bill(p)
	id, err := e.QueueDelivery(ctx, Delivery{Purpose: "statement", Type: "email", Trigger: "manual", StatementID: &st.ID, Subject: "s", Body: "amount due", Recipient: "a@b.c"})
	e.must(err)
	_, err = e.Claim(ctx, 0)
	e.must(err)
	e.must(e.SetPaid(ctx, st.ID, true))
	e.must(e.RecoverSending(ctx))
	d, err := e.GetDelivery(ctx, id)
	e.must(err)
	if d.Body != "" || d.Subject != "" || d.State != "unknown" { // a retry has to render it again
		t.Fatalf("the old text stayed: %+v", d)
	}
}

// R11: person and note can be saved while a hard overlap keeps the review open
func TestNoteSavesWhileAnOverlapIsOpen(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	a := e.charge("AB12", 100000, 110000, e.now.Add(-9*time.Hour))
	b := e.charge("AB12", 100000, 120000, e.now.Add(-7*time.Hour))
	e.must(e.confirm(b))
	e.bill(p)
	e.must(e.update(a, SessionPatch{Note: ptr("not ours?")}))
	x := e.session(a)
	if x.Note != "not ours?" || !hasReview(x, "overlap") {
		t.Fatalf("%+v", x)
	}
}

// R2: a preview that is still true creates without a conflict, one that is not true any more is refused
func TestHashOfAStalePreviewIsRefused(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	e.charge("AB12", 100000, 110000, e.now.Add(-9*time.Hour))
	pv, err := e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(err)
	e.charge("AB12", 110000, 120000, e.now.Add(-7*time.Hour)) // one more line since the preview
	_, err = e.CreateStatement(ctx, p, "2026-12-31", pv.Hash)
	mustErr(t, err, 409, "changed since the preview")
	pv, err = e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(err)
	if _, err = e.CreateStatement(ctx, p, "2026-12-31", pv.Hash); err != nil {
		t.Fatal(err)
	}
}
