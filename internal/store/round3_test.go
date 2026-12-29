package store

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func (e *env) reasons(id int64) string { return strings.Join(e.session(id).ReviewReasons, ",") }

func (e *env) count(q string, args ...any) (n int) {
	e.must(e.r.QueryRow(q, args...).Scan(&n))
	return
}

func (e *env) events(typ string) int {
	l, _ := e.ListEvents(ctx, typ, nil, nil, 100)
	return len(l)
}

func (e *env) priced() (person int64) {
	person = e.person("Anna")
	e.card("AB12", person)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	return
}

func mustErr(t *testing.T, err error, code int, part string) {
	t.Helper()
	se, ok := err.(*Err)
	if !ok || se.Code != code || !strings.Contains(se.Msg, part) {
		t.Fatalf("want %d %q, got %v", code, part, err)
	}
}

// P1-1: assign_earlier only fills sessions nobody owned; no owner interval is touched or overlapped
func TestAssignEarlierKeepsOwners(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.person("Alice"), e.person("Bob")
	card := e.card("TAG", alice) // Alice owns it since 2020
	feb := e.charge("TAG", 0, 20000, e.now.AddDate(0, -1, 0))
	free := e.charge("ZZ", 0, 1000, e.now.AddDate(0, -1, 0))
	e.must(e.UpdateCard(ctx, card, CardPatch{Archived: ptr(true)}))
	e.must0(e.CreateCard(ctx, "TAG", "", "rfid", bob, nil, Earlier))
	e.must0(e.CreateCard(ctx, "ZZ", "", "rfid", bob, nil, Earlier))
	if x := e.session(feb); x.PersonName != "Alice" {
		t.Fatalf("Alice's session moved to %q", x.PersonName)
	}
	if x := e.session(free); x.PersonName != "Bob" {
		t.Fatalf("the unowned session was not given to Bob: %+v", x)
	}
	if n := e.count(`SELECT count(*) FROM card_owners WHERE uid='ZZ'`); n != 1 {
		t.Fatalf("%d owner intervals for ZZ", n)
	}
	// the database refuses overlapping owners outright
	_, err := e.w.Exec(`INSERT INTO card_owners(uid,person_id,from_at) VALUES('TAG',?,?)`, bob, ts(e.now.AddDate(-1, 0, 0)))
	if err == nil {
		t.Fatal("overlapping ownership accepted")
	}
}

// P2-1: only complete, ordered values can be confirmed
func TestConfirmNeedsCompleteData(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 77, MeterStop: 250000, TS: e.now, HasTS: true, UID: "AB12"}))
	id := e.lastSession()
	mustErr(t, e.update(id, SessionPatch{Reviewed: ptr(true)}), 400, "start reading")
	if x := e.session(id); !x.NeedsReview {
		t.Fatal("the review was closed")
	}
	mustErr(t, e.update(id, SessionPatch{Reviewed: ptr(true), MeterStartWh: Opt[int64]{true, i64(300000)}}), 400, "lower")
	e.must(e.update(id, SessionPatch{Reviewed: ptr(true), MeterStartWh: Opt[int64]{true, i64(245000)}, PersonID: Opt[int64]{true, &p}}))
	if x := e.session(id); x.NeedsReview || x.EnergyWh != 5000 || !x.Billable() {
		t.Fatalf("%+v", x)
	}
}

// P2-2: the preview hash covers labels and times, not only energy and amounts
func TestPreviewHashCoversTheLines(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	card := int64(1)
	id := e.charge("AB12", 0, 5000, e.now.Add(-5*time.Hour))
	pv, err := e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(err)
	e.must(e.UpdateCard(ctx, card, CardPatch{Label: ptr("Garage guest")}))
	_, err = e.CreateStatement(ctx, p, "2026-12-31", pv.Hash)
	mustErr(t, err, 409, "changed")
	pv, _ = e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(e.update(id, SessionPatch{StoppedAt: ptr(e.now.Add(-3 * time.Hour).Format(time.RFC3339)), Reviewed: ptr(true)})) // same energy, other time
	_, err = e.CreateStatement(ctx, p, "2026-12-31", pv.Hash)
	mustErr(t, err, 409, "changed")
}

// P2-3: a session without energy that is not billed yet still blocks archiving
func TestArchiveBlockedByUnbilledZeroEnergy(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "AB12", NoMeter: true, TS: e.now, HasTS: true})
	e.must(err)
	e.stop(o.ID, 250000, e.now.Add(time.Hour))
	if x := e.session(o.ID); x.EnergyWh != 0 || !x.NeedsReview {
		t.Fatalf("%+v", x)
	}
	mustErr(t, e.UpdatePerson(ctx, p, PersonPatch{Archived: ptr(true)}), 409, "Anna")
}

// P2-4: a person is created completely or not at all
func TestCreatePersonIsAtomic(t *testing.T) {
	e := newEnv(t)
	_, err := e.CreatePerson(ctx, PersonIn{Name: "Anna", Email: "invalid", MonthlyEmail: true})
	mustErr(t, err, 400, "email")
	if l, _ := e.ListPeople(ctx, true); len(l) != 0 {
		t.Fatalf("a rejected request left %+v", l)
	}
	id, err := e.CreatePerson(ctx, PersonIn{Name: "Anna", Email: "a@example.org", MonthlyEmail: true})
	e.must(err)
	if l, _ := e.ListPeople(ctx, true); len(l) != 1 || l[0].ID != id || !l[0].MonthlyEmail || l[0].Email != "a@example.org" {
		t.Fatalf("%+v", l)
	}
}

// P1-3: the owner follows the corrected start
func TestCorrectedStartDecidesTheOwner(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.person("Alice"), e.person("Bob")
	card := e.card("TAG", alice)
	e.now = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	e.must(e.UpdateCard(ctx, card, CardPatch{PersonID: &bob})) // Bob from noon
	e.now = e.now.Add(30 * time.Minute)
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "TAG", MeterStart: 1000, TS: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC), HasTS: true})
	e.must(err)
	e.stop(o.ID, 2000, e.now.Add(time.Hour))
	if x := e.session(o.ID); x.PersonName != "Bob" || !hasReview(x, "start_ts") {
		t.Fatalf("%+v", x)
	}
	e.must(e.update(o.ID, SessionPatch{Reviewed: ptr(true), StartedAt: ptr("2026-03-10T11:00:00Z")}))
	if x := e.session(o.ID); x.PersonName != "Alice" || x.NeedsReview {
		t.Fatalf("the corrected start must decide the owner: %+v", x)
	}
}

// P1-4: a reading that arrives after a confirmation reopens the review although the derived values stay the same
func TestNewReadingReopensAConfirmedReview(t *testing.T) {
	e := newEnv(t)
	e.priced()
	o := e.start("AB12", 100000, e.now)
	e.must(e.AddMeterValuesQuick(o.ID, 106000, e.now.Add(10*time.Minute)))
	e.stop(o.ID, 105000, e.now.Add(time.Hour))
	if e.reasons(o.ID) != "lower-stop" {
		t.Fatal(e.reasons(o.ID))
	}
	e.must(e.update(o.ID, SessionPatch{Reviewed: ptr(true)}))
	if e.session(o.ID).NeedsReview {
		t.Fatal("not confirmed")
	}
	e.must(e.AddMeterValuesQuick(o.ID, 120000, e.now.Add(20*time.Minute)))
	x := e.session(o.ID)
	if !hasReview(x, "changed-after-review") || x.Billable() || x.EnergyWh != 5000 {
		t.Fatalf("%+v", x)
	}
}

// P1-5: an edit made on a stale page is refused inside the transaction
func TestStaleVersionIsRefused(t *testing.T) {
	e := newEnv(t)
	e.priced()
	o := e.start("AB12", 100000, e.now)
	e.must(e.AddMeterValuesQuick(o.ID, 106000, e.now.Add(10*time.Minute)))
	e.stop(o.ID, 105000, e.now.Add(time.Hour))
	d, err := e.SessionDetail(ctx, o.ID)
	e.must(err)
	e.must(e.AddMeterValuesQuick(o.ID, 115000, e.now.Add(20*time.Minute))) // the estimate changes while the page is open
	mustErr(t, e.UpdateSession(ctx, o.ID, SessionPatch{Version: d.Version, Reviewed: ptr(true)}), 409, "has changed")
	mustErr(t, e.UpdateSession(ctx, o.ID, SessionPatch{Version: d.Version, Note: ptr("x")}), 409, "has changed")
	mustErr(t, e.IgnoreSession(ctx, o.ID, d.Version), 409, "has changed")
	mustErr(t, e.UpdateSession(ctx, o.ID, SessionPatch{Reviewed: ptr(true)}), 400, "version")
	if !e.session(o.ID).NeedsReview {
		t.Fatal("a refused edit closed the review")
	}
	e.must(e.update(o.ID, SessionPatch{Reviewed: ptr(true)}))
}

// P1-6 and g): a neighbour that arrives later, or a reported stop above the next start, is an overlap that no confirmation closes
func TestOverlapWithTheNextSession(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.start("AB12", 100000, e.now)
	e.must(e.AddMeterValuesQuick(a.ID, 105000, e.now.Add(10*time.Minute)))
	c := e.charge("AB12", 115000, 116000, e.now.Add(3*time.Hour))
	e.must(e.update(a.ID, SessionPatch{Reviewed: ptr(true), MeterStopWh: Opt[int64]{true, i64(115000)}})) // from the register history
	if x := e.session(a.ID); x.NeedsReview || x.EnergyWh != 15000 || !x.Billable() {
		t.Fatalf("%+v", x)
	}
	b := e.charge("AB12", 105000, 115000, e.now.Add(90*time.Minute)) // replayed later
	x := e.session(a.ID)
	if !hasReview(x, "overlap") || x.Billable() {
		t.Fatalf("A must not be billable next to B: %+v", x)
	}
	mustErr(t, e.update(a.ID, SessionPatch{Reviewed: ptr(true)}), 400, "next session")
	if !e.session(b).Billable() || !e.session(c).Billable() {
		t.Fatal("the neighbours stay billable")
	}
	// a reported stop above the next start is the same
	d := e.charge("AB12", 120000, 131000, e.now.Add(5*time.Hour))
	e.charge("AB12", 130000, 131000, e.now.Add(6*time.Hour))
	if x := e.session(d); !hasReview(x, "overlap") {
		t.Fatalf("%+v", x)
	}
}

// P2-7: neighbours follow corrections and ignoring
func TestNeighbourBoundsFollowCorrections(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.start("AB12", 100000, e.now)
	e.must(e.AddMeterValuesQuick(a.ID, 110000, e.now.Add(10*time.Minute)))
	b := e.charge("AB12", 105000, 106000, e.now.Add(2*time.Hour))
	if x := e.session(a.ID); x.EnergyWh != 5000 {
		t.Fatalf("A is capped at B's start: %+v", x)
	}
	e.must(e.update(b, SessionPatch{MeterStartWh: Opt[int64]{true, i64(110000)}, MeterStopWh: Opt[int64]{true, i64(111000)}}))
	x := e.session(a.ID)
	if x.EnergyWh != 10000 || x.GapBeforeWh != nil || e.session(b).GapBeforeWh != nil {
		t.Fatalf("A must follow B's corrected start: %+v", x)
	}
	// an ignored session is no neighbour
	x2 := e.start("AB12", 105000, e.now.Add(30*time.Minute))
	e.stop(x2.ID, 104000, e.now.Add(40*time.Minute))
	if e.session(a.ID).EnergyWh != 5000 || !hasReview(e.session(x2.ID), "negative") {
		t.Fatalf("%+v", e.session(a.ID))
	}
	e.must(e.ignore(x2.ID))
	if x := e.session(a.ID); x.EnergyWh != 10000 {
		t.Fatalf("A must be bounded by the next session that counts: %+v", x)
	}
}

// P2-8: a repeated placeholder stop is the same fact, whichever session it reached
func TestPlaceholderStopRepeat(t *testing.T) {
	e := newEnv(t)
	e.priced()
	for i, id := range []int64{-1, 0} {
		at := e.now.Add(time.Duration(i) * 5 * time.Hour)
		a := e.start("AB12", 100000+int64(i)*10000, at)
		for range 2 { // the second delivery finds no running session any more
			e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: id, MeterStop: 105000 + int64(i)*10000, TS: at.Add(time.Hour), HasTS: true, UID: "AB12"}))
		}
		if n := e.count(`SELECT count(*) FROM sessions`); n != i+1 {
			t.Fatalf("id %d: %d sessions", id, n)
		}
		if x := e.session(a.ID); x.EnergyWh != 5000 || x.State != "completed" {
			t.Fatalf("%+v", x)
		}
	}
}

// P2-6, P2-9 and rule 5: readings without a transaction id are no facts
func TestReadingWithoutTransactionIsNoFact(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	lim := int64(1000)
	e.must(e.UpdatePerson(ctx, p, PersonPatch{MonthlyLimitWh: Opt[int64]{true, &lim}}))
	o := e.start("AB12", 100000, e.now)
	put := func(conn int, wh int64, at time.Time) MeterOut {
		out, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: conn, Samples: []Sample{{TS: at, HasTS: true, EnergyWh: i64(wh), PowerW: i64(7000)}}})
		e.must(err)
		return out
	}
	out := put(1, 130000, e.now.Add(time.Minute))
	x := e.session(o.ID)
	if out.RemoteStop || out.SessionID != 0 || x.LastMeterWh != nil || x.EnergyWh != 0 || e.events("limit.reached") != 0 {
		t.Fatalf("%+v %+v", out, x)
	}
	e.now = e.now.Add(time.Minute)
	if r, ok := e.RunningSession(ctx, "CP1", 1); !ok || r.EnergyWh != 30000 || r.PowerW == nil || *r.PowerW != 7000 || e.session(o.ID).EnergyWh != 0 {
		t.Fatalf("live view %+v", r)
	}
	e.now = e.now.Add(10 * time.Minute) // too old for the live view
	if r, _ := e.RunningSession(ctx, "CP1", 1); r.EnergyWh != 0 {
		t.Fatalf("stale live reading shown: %+v", r)
	}
	put(0, 140000, e.now)                 // the whole charger: no session
	put(2, 140000, e.now)                 // another connector
	put(1, 150000, e.now.Add(-time.Hour)) // too old
	if r, _ := e.RunningSession(ctx, "CP1", 1); r.EnergyWh != 0 {
		t.Fatalf("%+v", r)
	}
	e.stop(o.ID, 101000, e.now)
	if x := e.session(o.ID); x.EnergyWh != 1000 || x.NeedsReview {
		t.Fatalf("the end must come from the stop alone: %+v", x)
	}
}

// P2-10: each new review and each late episode is announced once, independent of pruned events
func TestReviewEpisodesAnnouncedOnce(t *testing.T) {
	e := newEnv(t)
	e.priced()
	a := e.start("AB12", 100000, e.now)
	e.must(e.AddMeterValuesQuick(a.ID, 105000, e.now.Add(10*time.Minute)))
	e.start("AB12", 105000, e.now.Add(3*time.Hour)) // the next session ends A: estimated
	if n := e.events("session.needs_review"); n != 1 {
		t.Fatalf("%d", n)
	}
	e.must(e.update(a.ID, SessionPatch{Reviewed: ptr(true)}))
	e.stop(a.ID, 106000, e.now.Add(time.Hour)) // the real stop arrives
	if !hasReview(e.session(a.ID), "changed-after-review") || e.events("session.needs_review") != 2 {
		t.Fatalf("%d %v", e.events("session.needs_review"), e.reasons(a.ID))
	}
	e.stop(a.ID, 106000, e.now.Add(time.Hour)) // a repetition
	_, err := e.w.Exec(`DELETE FROM events`)
	e.must(err)
	e.must(e.tx(ctx, func(tx *sql.Tx) error { _, err := e.rederive(ctx, tx, a.ID); return err }))
	if n := e.events("session.needs_review"); n != 0 {
		t.Fatalf("pruned events must not make it announce again: %d", n)
	}
}

// P2-10: late energy is announced once per statement
func TestLateEnergyAnnouncedPerStatement(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	o := e.charge("AB12", 1000, 2000, e.now.Add(-5*time.Hour))
	late := func() (n int) {
		l, _ := e.ListEvents(ctx, "session.needs_review", nil, nil, 100)
		for _, ev := range l {
			if ev.Detail["reasons"] == "energy arrived after billing" {
				n++
			}
		}
		return
	}
	st, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	e.stop(o, 3000, e.now.Add(-3*time.Hour))
	e.stop(o, 4000, e.now.Add(-2*time.Hour))
	if late() != 1 {
		t.Fatalf("%d late events", late())
	}
	e.must(e.CancelStatement(ctx, st.ID))
	e.must(e.update(o, SessionPatch{Reviewed: ptr(true)}))
	_, err = e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	e.stop(o, 5000, e.now.Add(-time.Hour))
	if late() != 2 {
		t.Fatalf("%d late events", late())
	}
}

// P2-12 and l): nothing leaves for a deleted channel, no delivery.failed for it
func TestDeletedChannelDismissesQueuedEmail(t *testing.T) {
	e := newEnv(t)
	cid, err := e.SaveChannel(ctx, Channel{Name: "Email", Type: "email", Enabled: true, Events: []string{"session.started"}, Config: ChannelConfig{To: []string{"a@example.org"}}})
	e.must(err)
	q := func() int64 {
		id, err := e.QueueDelivery(ctx, Delivery{Purpose: "notification", Type: "email", Trigger: "event", ChannelID: &cid, ChannelName: "Email", Recipient: "a@example.org", Subject: "s", Body: "b"})
		e.must(err)
		return id
	}
	sending := q()
	d, err := e.Claim(ctx, sending)
	e.must(err)
	if d == nil {
		t.Fatal("not claimed")
	}
	waiting := q()
	e.must(e.DeleteChannel(ctx, cid))
	if x, _ := e.GetDelivery(ctx, waiting); x.State != "dismissed" {
		t.Fatalf("%+v", x)
	}
	late := q() // queued by a dispatch that raced the delete
	if d, _ := e.Claim(ctx, late); d != nil {
		t.Fatalf("claimed for a deleted channel: %+v", d)
	}
	if x, _ := e.GetDelivery(ctx, late); x.State != "dismissed" {
		t.Fatalf("%+v", x)
	}
	e.must(e.Finish(ctx, sending, Result{Outcome: "retry", Err: "temporary", Retry: e.now.Add(time.Minute)}))
	if x, _ := e.GetDelivery(ctx, sending); x.State != "dismissed" {
		t.Fatalf("%+v", x)
	}
	// a permanent error on a deleted channel is not worth a delivery.failed
	again := q()
	_, err = e.Claim(ctx, again)
	e.must(err)
	_ = again
	if n := e.events("delivery.failed"); n != 0 {
		t.Fatalf("%d delivery.failed", n)
	}
}

// l): a permanent error on a cancelled statement is dismissed too
func TestPermanentErrorOnCancelledStatement(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	e.charge("AB12", 0, 1000, e.now.Add(-time.Hour))
	st, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	id, err := e.QueueDelivery(ctx, Delivery{Purpose: "statement", Type: "email", Trigger: "manual", StatementID: &st.ID, PersonID: &p, Recipient: "a@example.org", Subject: "s", Body: "b"})
	e.must(err)
	_, err = e.Claim(ctx, id)
	e.must(err)
	e.must(e.CancelStatement(ctx, st.ID))
	e.must(e.Finish(ctx, id, Result{Outcome: "failed", Err: "550 no such user"}))
	if x, _ := e.GetDelivery(ctx, id); x.State != "dismissed" || e.events("delivery.failed") != 0 {
		t.Fatalf("%+v", x)
	}
}

// P3-1: a negative register is no reading
func TestNegativeMeterIsMissing(t *testing.T) {
	e := newEnv(t)
	e.priced()
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "AB12", MeterStart: -1, TS: e.now, HasTS: true})
	e.must(err)
	e.stop(o.ID, 250000, e.now.Add(time.Hour))
	x := e.session(o.ID)
	if x.MeterStartWh != nil || !hasReview(x, "no-meter-start") || x.Billable() || x.EnergyWh != 0 {
		t.Fatalf("%+v", x)
	}
}

// d): a card whose owner was archived is free again
func TestCardOfArchivedPersonIsFree(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.person("Alice"), e.person("Bob")
	e.card("TAG", alice)
	e.must(e.UpdatePerson(ctx, alice, PersonPatch{Archived: ptr(true)}))
	if r, _ := e.Authorize(ctx, "TAG", "CP1"); r.Status != "Invalid" {
		t.Fatalf("%+v", r)
	}
	l, _ := e.RejectedTags(ctx)
	if len(l) != 1 || l[0].UID != "TAG" {
		t.Fatalf("the card must be listed as unknown: %+v", l)
	}
	e.must0(e.CreateCard(ctx, "TAG", "", "rfid", bob, nil, time.Time{}))
	if r, _ := e.Authorize(ctx, "TAG", "CP1"); r.Status != "Accepted" {
		t.Fatalf("%+v", r)
	}
	if n := e.count(`SELECT count(*) FROM card_owners WHERE uid='TAG' AND until_at IS NULL AND person_id=?`, bob); n != 1 {
		t.Fatal("Bob is not the owner")
	}
}

// f): a lost stop is a guess; a later fact takes it back
func TestLostIsTakenBack(t *testing.T) {
	e := newEnv(t)
	e.priced()
	o := e.start("AB12", 100000, e.now)
	e.must(e.AddMeterValuesQuick(o.ID, 101000, e.now.Add(10*time.Minute)))
	e.now = e.now.Add(time.Hour)
	_, err := e.w.Exec(`UPDATE sessions SET lost_at=? WHERE id=?`, ts(e.now), o.ID)
	e.must(err)
	e.must(e.tx(ctx, func(tx *sql.Tx) error { _, err := e.rederive(ctx, tx, o.ID); return err }))
	if x := e.session(o.ID); x.State != "estimated" {
		t.Fatalf("%+v", x)
	}
	e.now = e.now.Add(time.Minute)
	e.must(e.AddMeterValuesQuick(o.ID, 102000, e.now))
	if x := e.session(o.ID); x.State != "active" {
		t.Fatalf("a later reading must make the session run again: %+v", x)
	}
}

// h): corrections cannot hide energy that arrives after billing
func TestLateEnergyIgnoresCorrections(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	o := e.start("AB12", 1000, e.now.Add(-5*time.Hour))
	e.stop(o.ID, 3000, e.now.Add(-4*time.Hour))
	e.must(e.update(o.ID, SessionPatch{MeterStopWh: Opt[int64]{true, i64(3000)}}))
	_, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	e.stop(o.ID, 6000, e.now.Add(-3*time.Hour))
	x := e.session(o.ID)
	if x.LateEnergyWh == nil || *x.LateEnergyWh != 3000 || x.EnergyWh != 2000 {
		t.Fatalf("%+v", x)
	}
}

// j): a card used a few minutes before it was assigned (clock difference) belongs to its new owner
func TestCardUsedJustBeforeAssignment(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	near := e.charge("NEW1", 0, 1000, e.now.Add(-3*time.Minute))
	far := e.charge("NEW1", 1000, 2000, e.now.Add(-30*time.Minute))
	e.must0(e.CreateCard(ctx, "NEW1", "", "rfid", p, nil, time.Time{}))
	if e.session(near).PersonName != "Anna" || e.session(far).PersonID != nil {
		t.Fatalf("%+v %+v", e.session(near), e.session(far))
	}
}

// b): more than 200 kWh in one session needs a second look, which can be confirmed
func TestImplausibleEnergy(t *testing.T) {
	e := newEnv(t)
	e.priced()
	id := e.charge("AB12", 0, 250000, e.now.Add(-time.Hour))
	x := e.session(id)
	if !hasReview(x, "implausible") || x.Billable() {
		t.Fatalf("%+v", x)
	}
	e.must(e.update(id, SessionPatch{Reviewed: ptr(true)}))
	if x := e.session(id); x.NeedsReview || !x.Billable() {
		t.Fatalf("%+v", x)
	}
}

// a): a billed session is read-only, cancelling the statement makes it correctable again
func TestCorrectionsAfterReviewAndCancel(t *testing.T) {
	e := newEnv(t)
	p := e.priced()
	id := e.charge("AB12", 0, 5000, e.now.Add(-time.Hour))
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(5500)}})) // clean session, no review needed
	st, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	mustErr(t, e.update(id, SessionPatch{Note: ptr("x")}), 409, "read-only")
	e.must(e.CancelStatement(ctx, st.ID))
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(5000)}}))
}

// P3-5: "Save and mark as reviewed" with only a person closes the review
func TestPersonOnlySaveConfirms(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	o := e.start("ZZ99", 1000, e.now.Add(-2*time.Hour))
	e.must(e.AddMeterValuesQuick(o.ID, 5000, e.now.Add(-90*time.Minute)))
	e.stop(o.ID, 2000, e.now.Add(-time.Hour))
	if x := e.session(o.ID); !hasReview(x, "lower-stop") || x.PersonID != nil {
		t.Fatalf("%+v", x)
	}
	e.must(e.update(o.ID, SessionPatch{PersonID: Opt[int64]{true, &p}, Reviewed: ptr(true)}))
	if x := e.session(o.ID); x.NeedsReview || !x.Billable() {
		t.Fatalf("%+v", x)
	}
}
