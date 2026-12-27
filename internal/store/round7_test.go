package store

import (
	"testing"
	"time"
)

// A reading of the running session says nothing about finished ones: deriving them for every message makes a charger with
// a long unbilled history slower and slower.
func TestReadingLeavesFinishedSessionsAlone(t *testing.T) {
	e := newEnv(t)
	e.card("X1", e.priced())
	at := e.now.Add(-10 * 24 * time.Hour)
	var first int64
	for i := int64(0); i < 5; i++ {
		id := e.charge("X1", 100_000+i*1000, 101_000+i*1000, at.Add(time.Duration(i)*24*time.Hour))
		if i == 0 {
			first = id
		}
	}
	run := e.start("X1", 105_000, e.now.Add(-time.Hour))
	_, err := e.w.Exec(`UPDATE sessions SET stop_reason='untouched' WHERE id=?`, first)
	e.must(err)
	e.must(e.AddMeterValuesQuick(run.ID, 105_500, e.now.Add(-30*time.Minute)))
	e.stop(run.ID, 106_000, e.now)
	if n := e.count(`SELECT count(*) FROM sessions WHERE id=? AND stop_reason='untouched'`, first); n != 1 {
		t.Fatal("a reading derived a finished session again")
	}
}

// Cancelling frees the range for sessions that were blocked by it, also when they are not neighbours.
func TestCancelReleasesDistantBlockedSession(t *testing.T) {
	e := newEnv(t)
	anna := e.priced()
	ben := e.person("Ben")
	e.card("A1", anna)
	e.card("B1", ben)
	at := e.now.Add(-20 * 24 * time.Hour)
	e.charge("A1", 100_000, 120_000, at)
	st := e.bill(anna)
	e.charge("B1", 109_000, 109_500, at.Add(4*24*time.Hour))
	far := e.charge("B1", 110_000, 111_000, at.Add(5*24*time.Hour))
	e.charge("B1", 121_000, 122_000, at.Add(6*24*time.Hour))
	if !e.session(far).NeedsReview {
		t.Fatal("a session inside a billed range is not blocked")
	}
	e.must(e.CancelStatement(ctx, st.ID))
	if r := e.reasons(far); r != "" {
		t.Fatalf("still blocked after the cancel: %s", r)
	}
}

func TestBilling400(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	e := newEnv(t)
	p := e.priced()
	for i := int64(0); i < 400; i++ {
		e.charge("AB12", 100000+i*1000, 101000+i*1000, e.now.Add(time.Duration(i-400)*2*time.Hour))
	}
	start := time.Now()
	preview, err := e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(err)
	st, err := e.CreateStatement(ctx, p, "2026-12-31", preview.Hash)
	e.must(err)
	e.must(e.CancelStatement(ctx, st.ID))
	elapsed := time.Since(start)
	t.Logf("preview, create and cancel took %v", elapsed)
	if st.Count != 400 || elapsed >= 10*time.Second {
		t.Fatalf("%d sessions in %v", st.Count, elapsed)
	}
}

func TestConnectorRestartCannotReleaseOrphan(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		e := newEnv(t)
		a, b := e.priced(), e.person("Bob")
		e.card("CD34", b)
		e.now = e.now.Add(6 * time.Hour)
		id := e.charge("AB12", 100000, 120000, e.now.Add(-6*time.Hour))
		other, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 2, UID: "ZZ99", MeterStart: 500000, TS: e.now.Add(-3 * time.Hour), HasTS: true})
		e.must(err)
		e.stop(other.ID, 510000, e.now.Add(-2*time.Hour))
		e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 99999, UID: "CD34", MeterStop: 110000, TS: e.now.Add(-time.Hour), HasTS: true}))
		var orphan int64
		e.must(e.r.QueryRow("SELECT id FROM sessions WHERE orphan_key<>''").Scan(&orphan))
		e.must(e.update(orphan, SessionPatch{MeterStartWh: Opt[int64]{true, i64(105000)}, Reviewed: ptr(true)}))
		if reverse {
			a, b = b, a
			orphan = id
		}
		e.bill(a)
		p, err := e.PreviewStatement(ctx, b, "2026-12-31")
		e.must(err)
		if !hasReview(e.session(orphan), "overlap") || len(p.Items) != 0 {
			t.Errorf("reverse=%v: second range unprotected", reverse)
		}
	}
}

func TestSaveOpenReview(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	at := e.now.Add(-3 * time.Hour)
	id := e.start("AB12", 100000, at).ID
	e.must(e.AddMeterValuesQuick(id, 115000, at.Add(10*time.Minute)))
	e.stop(id, 110000, at.Add(time.Hour))
	if e.reasons(id) != "lower-stop" {
		t.Fatal(e.reasons(id))
	}
	patch := SessionPatch{StoppedAt: ptr(ts(at.Add(65 * time.Minute)))}
	e.must(e.update(id, patch))
	pv, err := e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(err)
	if !e.session(id).NeedsReview || len(pv.Items) > 0 {
		t.Fatal("save approved the review")
	}
	patch.Reviewed = ptr(true)
	e.must(e.update(id, patch))
	if !e.session(id).Billable() {
		t.Fatal(e.reasons(id))
	}
	e.must(e.update(id, SessionPatch{StoppedAt: ptr(ts(at.Add(66 * time.Minute)))}))
	if !e.session(id).Billable() {
		t.Fatal(e.reasons(id))
	}
}

func TestSaveAfterRemovingLastReviewReason(t *testing.T) {
	e := newEnv(t)
	e.priced()
	id := e.charge("AB12", 100000, 400000, e.now.Add(-3*time.Hour))
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(110000)}}))
	if e.session(id).Billable() || !e.session(id).NeedsReview {
		t.Fatal("correcting an implausible reading approved it")
	}
	e.must(e.confirm(id))
	if !e.session(id).Billable() {
		t.Fatal(e.reasons(id))
	}
}

func TestDurableAnnouncements(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	e.charge("AB12", 100000, 110000, e.now.Add(-6*time.Hour))
	e.must(e.UpdatePerson(ctx, p, PersonPatch{MonthlyLimitWh: Opt[int64]{true, i64(15000)}}))
	at := e.now.Add(-3 * time.Hour)
	id := e.charge("AB12", 116000, 126000, at)
	st := e.bill(p)
	if e.events("energy.unattributed") != 1 || e.events("limit.reached") != 1 {
		t.Fatal("missing initial events")
	}
	_, err := e.w.Exec("UPDATE events SET dispatched=1")
	e.must(err)
	e.must(e.PruneNotify(ctx, e.now.Add(time.Hour)))
	e.must(e.CancelStatement(ctx, st.ID))
	e.stop(id, 126000, at.Add(time.Hour))
	for _, typ := range []string{"energy.unattributed", "limit.reached"} {
		if e.events(typ) != 0 {
			t.Errorf("repeated %s", typ)
		}
	}
}

func TestOperatorGapStaysQuiet(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.charge("AB12", 100000, 110000, e.now.Add(-5*time.Hour))
	b := e.start("AB12", 110000, e.now.Add(-time.Hour))
	e.must(e.update(a, SessionPatch{MeterStopWh: Opt[int64]{true, i64(104000)}, Reviewed: ptr(true)}))
	e.must(e.AddMeterValuesQuick(b.ID, 111000, e.now))
	if e.events("energy.unattributed") != 0 {
		t.Fatal("announced an operator edit")
	}
}

func TestLabelWithinClockAllowance(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	c := e.card("CD34", p)
	e.must(e.UpdateCard(ctx, c, CardPatch{Label: ptr("Old fob")}))
	e.must(e.UpdateCard(ctx, c, CardPatch{Archived: ptr(true)}))
	e.now = e.now.Add(time.Hour)
	e.must(e.UpdateCard(ctx, c, CardPatch{Archived: ptr(false), Label: ptr("Garage card")}))
	at := e.now.Add(-2 * time.Minute)
	e.now = e.now.Add(2 * time.Hour)
	e.charge("CD34", 100000, 110000, at)
	if label := e.bill(p).Items[0].CardLabel; label != "Garage card" {
		t.Fatal(label)
	}
}

func TestRepeatedReconnects(t *testing.T) {
	for _, offline := range []bool{false, true} {
		e := newEnv(t)
		available := StatusIn{Connector: 1, Status: "Available"}
		if offline {
			e.must(e.SetStatus(ctx, "CP1", available))
			e.now = e.now.Add(2 * time.Minute)
		}
		id := e.start("AB12", 100000, e.now.Add(-time.Minute)).ID
		e.must(e.SetStatus(ctx, "CP1", available))
		for i := 5; i <= 70; i += 5 {
			e.now = e.now.Add(5 * time.Minute)
			e.must(e.Seen(ctx, "CP1", "10.0.0.1"))
			e.must(e.SetStatus(ctx, "CP1", available))
			_, err := e.SweepLostStops(ctx)
			e.must(err)
			if active := e.session(id).State == "active"; active != (i < 60) {
				t.Errorf("offline=%v, minute %d: active=%v", offline, i, active)
				break
			}
		}
	}
}

func TestPaymentBeforeQueue(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	e.charge("AB12", 100000, 110000, e.now.Add(-3*time.Hour))
	st := e.bill(p)
	d := Delivery{Purpose: "statement", Type: "email", Trigger: "manual", StatementID: &st.ID, Subject: "Due", Body: "Pay", Recipient: "a@b.c", State: "failed"}
	e.must(e.SetPaid(ctx, st.ID, true))
	id, err := e.QueueDelivery(ctx, d)
	e.must(err)
	check := func() {
		got, err := e.GetDelivery(ctx, id)
		e.must(err)
		if got.Body != "" || got.Subject != "" {
			t.Error("stale demand")
		}
	}
	check()
	d.ID = id
	e.must(e.UpdateRendered(ctx, &d))
	check()
	e.must(e.Retry(ctx, id))
	queued, err := e.Claim(ctx, id)
	e.must(err)
	if queued == nil || queued.Body != "" {
		t.Fatal("retry must render before sending")
	}
}

func TestScheduledPreviewOrder(t *testing.T) {
	e := newEnv(t)
	a, b := e.priced(), e.person("Bob")
	e.card("CD34", b)
	e.charge("AB12", 100000, 120000, e.now.Add(-9*time.Hour))
	e.charge("AB12", 50000, 60000, e.now.Add(-7*time.Hour))
	e.charge("CD34", 110000, 120000, e.now.Add(-5*time.Hour))
	pv, err := e.PreviewStatements(ctx, []int64{a, b}, "2026-12-31")
	e.must(err)
	if e.count("SELECT count(*) FROM statements") != 0 {
		t.Fatal("preview committed")
	}
	st := e.bill(a)
	if pv[0].TotalWh+pv[1].TotalWh != st.TotalWh || st.TotalWh != 30000 || len(pv[1].Items) != 0 {
		t.Fatalf("dry run %d + %d, created %d", pv[0].TotalWh, pv[1].TotalWh, st.TotalWh)
	}
}

// An earlier session that came with the assignment keeps the name the card had for that person.
func TestLabelOfEarlierSessionsAfterHandover(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.priced(), e.person("Bob")
	e.charge("EF56", 100_000, 110_000, e.now.Add(-24*time.Hour))
	card, err := e.CreateCard(ctx, "EF56", "Alice fob", "rfid", alice, nil, Earlier)
	e.must(err)
	e.now = e.now.Add(time.Hour)
	e.must(e.UpdateCard(ctx, card, CardPatch{PersonID: &bob, Label: ptr("Bob fob")}))
	if label := e.bill(alice).Items[0].CardLabel; label != "Alice fob" {
		t.Fatal(label)
	}
}
