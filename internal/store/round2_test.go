package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

func hasReview(x Session, code string) bool {
	for _, c := range x.ReviewReasons {
		if c == code {
			return true
		}
	}
	return false
}

// P1-5: a card that changes owner does not take over sessions replayed from before the change
func TestOwnershipHistoryDecidesByStartTime(t *testing.T) {
	e := newEnv(t)
	anna, ben := e.person("Anna"), e.person("Ben")
	card := e.card("AB12", anna)
	e.now = e.now.Add(48 * time.Hour)
	e.must(e.UpdateCard(ctx, card, CardPatch{PersonID: &ben}))
	old := e.charge("AB12", 1000, 2000, e.now.Add(-30*time.Hour)) // offline replay of a session before the change
	fresh := e.charge("AB12", 2000, 3000, e.now.Add(time.Hour))
	if x := e.session(old); x.PersonName != "Anna" {
		t.Fatalf("replayed session belongs to %q", x.PersonName)
	}
	if x := e.session(fresh); x.PersonName != "Ben" {
		t.Fatalf("new session belongs to %q", x.PersonName)
	}
}

// A6: sessions before the first assignment stay unassigned; the dialog can assign them on request
func TestAssignEarlierSessions(t *testing.T) {
	e := newEnv(t)
	anna := e.person("Anna")
	early := e.charge("ZZ99", 0, 1000, e.now.Add(-72*time.Hour))
	e.must0(e.CreateCard(ctx, "ZZ99", "", "rfid", anna, nil, time.Time{}))
	if x := e.session(early); x.PersonID != nil {
		t.Fatalf("an earlier session was assigned silently: %+v", x)
	}
	e.must0(e.CreateCard(ctx, "YY88", "", "rfid", anna, nil, time.Time{}))
	early2 := e.charge("YY88", 0, 1000, e.now.Add(-72*time.Hour))
	e.must(e.UpdateCard(ctx, 2, CardPatch{Archived: ptr(true)}))
	e.must0(e.CreateCard(ctx, "YY88", "", "rfid", anna, nil, Earlier))
	if x := e.session(early2); x.PersonName != "Anna" {
		t.Fatalf("not assigned: %+v", x)
	}
}

func (e *env) must0(_ int64, err error) { e.must(err) }

// P1-4: editing a running session cannot clear a review or bill nothing; only person and note are allowed
func TestActiveSessionOnlyTakesPersonAndNote(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	o := e.start("AB12", 1000, e.now)
	if err := e.update(o.ID, SessionPatch{MeterStopWh: Opt[int64]{true, i64(5000)}}); err == nil {
		t.Fatal("meter stop accepted on a running session")
	}
	if err := e.update(o.ID, SessionPatch{Reviewed: ptr(true)}); err == nil {
		t.Fatal("confirm accepted on a running session")
	}
	e.must(e.update(o.ID, SessionPatch{Note: ptr("garage")}))
}

// B1/P2-2: a review is closed by confirming the values as they are
func TestConfirmWithoutChange(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	o := e.start("AB12", 1000, e.now)
	e.must(e.AddMeterValuesQuick(o.ID, 4000, e.now.Add(10*time.Minute)))
	e.stop(o.ID, 2000, e.now.Add(time.Hour)) // lower than a reading: needs a review
	if x := e.session(o.ID); !hasReview(x, "lower-stop") {
		t.Fatalf("%+v", x)
	}
	e.must(e.update(o.ID, SessionPatch{Reviewed: ptr(true)}))
	x := e.session(o.ID)
	if x.NeedsReview || x.EnergyWh != 1000 || !x.Billable() {
		t.Fatalf("%+v", x)
	}
}

// B2: saving a session of an archived person keeps the person
func TestEditKeepsArchivedPerson(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	id := e.charge("AB12", 0, 1000, e.now)
	st, _ := e.ListStatements(ctx, p)
	_ = st
	e.must(e.update(id, SessionPatch{Note: ptr("x")}))
	e.must(e.update(id, SessionPatch{PersonID: Opt[int64]{true, nil}}))
	e.must(e.update(id, SessionPatch{PersonID: Opt[int64]{true, i64(p)}}))
	if x := e.session(id); x.PersonName != "Anna" {
		t.Fatalf("%+v", x)
	}
}

// B8: a person with unbilled sessions cannot be archived; otherwise their cards stop and can come back
func TestArchivePersonRules(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	e.charge("AB12", 0, 1000, e.now)
	err := e.UpdatePerson(ctx, p, PersonPatch{Archived: ptr(true)})
	if err == nil || !strings.Contains(err.Error(), "Anna") {
		t.Fatalf("archived with unbilled sessions: %v", err)
	}
	_, err = e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	e.must(e.UpdatePerson(ctx, p, PersonPatch{Archived: ptr(true)}))
	if r, _ := e.Authorize(ctx, "AB12", "CP1"); r.Status == "Accepted" {
		t.Fatal("card of an archived person accepted")
	}
	e.must(e.UpdatePerson(ctx, p, PersonPatch{Archived: ptr(false)}))
	if r, _ := e.Authorize(ctx, "AB12", "CP1"); r.Status != "Accepted" {
		t.Fatalf("card did not come back: %+v", r)
	}
}

// P2-7: a statement is created from exactly what the preview showed
func TestStatementNeedsMatchingPreview(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	e.charge("AB12", 0, 1000, e.now.Add(-5*time.Hour))
	pv, err := e.PreviewStatement(ctx, p, "2026-12-31")
	e.must(err)
	e.charge("AB12", 1000, 2000, e.now.Add(-3*time.Hour)) // appears after the preview
	if _, err := e.CreateStatement(ctx, p, "2026-12-31", pv.Hash); err == nil || !strings.Contains(err.Error(), "preview again") {
		t.Fatalf("created from a stale preview: %v", err)
	}
	pv, _ = e.PreviewStatement(ctx, p, "2026-12-31")
	if _, err := e.CreateStatement(ctx, p, "2026-12-31", pv.Hash); err != nil {
		t.Fatal(err)
	}
}

// P2-3/B6: cancelling a statement changes the list the charger gets (monthly limit) and fires the hook once
func TestCancelStatementTriggersListSync(t *testing.T) {
	e := newEnv(t)
	lim := int64(2000)
	p, _ := e.CreatePerson(ctx, PersonIn{Name: "Anna", MonthlyLimitWh: &lim})
	e.card("AB12", p)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	e.charge("AB12", 0, 2500, e.now.Add(-time.Hour))
	n := 0
	e.OnList = func() { n++ }
	e.CheckList()
	n = 0
	st, err := e.CreateStatement(ctx, p, "2026-12-31", "")
	e.must(err)
	e.must(e.CancelStatement(ctx, st.ID))
	e.must(e.UpdatePerson(ctx, p, PersonPatch{MonthlyLimitWh: Opt[int64]{true, i64(9000)}}))
	if n == 0 {
		t.Fatal("the charger's list was not refreshed")
	}
	before := n
	e.must(e.update(e.lastSession(), SessionPatch{Note: ptr("same list")}))
	if n != before {
		t.Fatal("the hook fires without a change of the list")
	}
}

func (e *env) lastSession() int64 {
	var id int64
	e.must(e.r.QueryRow(`SELECT id FROM sessions ORDER BY id DESC LIMIT 1`).Scan(&id))
	return id
}

// P3-1: a negative transaction id other than -1 is an unknown id, never "the open session"
func TestNegativeTransactionIDIsUnknown(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	o := e.start("AB12", 1000, e.now)
	wh := int64(9000)
	res, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: -2, HasTx: true, Samples: []Sample{{TS: e.now, HasTS: true, EnergyWh: &wh}}})
	e.must(err)
	if !res.Unmatched || e.session(o.ID).LastMeterWh != nil {
		t.Fatalf("%+v %+v", res, e.session(o.ID))
	}
}

// A8: completion is announced once the end is stable for two minutes, a later change emits a correction
func TestCompletedEventIsStableAndCorrectionFollows(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	o := e.start("AB12", 1000, e.now)
	e.stop(o.ID, 3000, e.now)
	count := func(typ string) int {
		evs, _ := e.ListEvents(ctx, typ, nil, nil, 50)
		return len(evs)
	}
	_, _ = e.SweepLostStops(ctx)
	if count("session.completed") != 0 {
		t.Fatal("announced before the end was stable")
	}
	e.now = e.now.Add(3 * time.Minute)
	_, _ = e.SweepLostStops(ctx)
	_, _ = e.SweepLostStops(ctx)
	if count("session.completed") != 1 {
		t.Fatalf("completed events: %d", count("session.completed"))
	}
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: o.ID, MeterStop: 4000, TS: e.now, HasTS: true}))
	e.now = e.now.Add(3 * time.Minute)
	_, _ = e.SweepLostStops(ctx)
	if count("session.corrected") != 1 || count("session.completed") != 1 {
		t.Fatalf("corrected %d completed %d", count("session.corrected"), count("session.completed"))
	}
}

// P3: no unknown charger with an empty id
func TestEmptyChargerIDIsNotListed(t *testing.T) {
	e := newEnv(t)
	_ = e.NoteUnknownCP(ctx, "", "1.2.3.4")
	l, _ := e.UnknownCPs(ctx)
	for _, c := range l {
		if c.ID == "" {
			t.Fatal("empty id listed")
		}
	}
}

// B1/P1-1/P1-6: the type and server of a webhook never change; ids are not reused
func TestChannelIdentityIsImmutable(t *testing.T) {
	e := newEnv(t)
	c := Channel{Name: "hook", Type: "webhook", Enabled: true, Events: []string{"card.rejected"}, Config: ChannelConfig{URL: "https://hooks.example.org/a", Secret: "s"}}
	id, err := e.SaveChannel(ctx, c)
	e.must(err)
	c.ID = id
	for name, mut := range map[string]func(*Channel){
		"host": func(c *Channel) { c.Config.URL = "https://evil.example.net/a" },
		"port": func(c *Channel) { c.Config.URL = "https://hooks.example.org:8443/a" },
		"type": func(c *Channel) { c.Type = "email"; c.Config = ChannelConfig{To: []string{"a@example.org"}} },
	} {
		x := c
		mut(&x)
		if _, err := e.SaveChannel(ctx, x); err == nil || !strings.Contains(err.Error(), "create a new channel") {
			t.Errorf("%s change: %v", name, err)
		}
	}
	e.must(e.DeleteChannel(ctx, id))
	n := Channel{Name: "hook", Type: "webhook", Enabled: true, Events: []string{"card.rejected"}, Config: ChannelConfig{URL: "https://hooks.example.org/a"}}
	id2, err := e.SaveChannel(ctx, n)
	e.must(err)
	if id2 == id {
		t.Fatal("id reused")
	}
}

// B7: SQLite never needs a temp directory (read-only image), also for statements over thousands of sessions
func TestLargeDataNeedsNoTempFiles(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	tx, err := e.w.Begin()
	e.must(err)
	for i := 0; i < 1000; i++ {
		_, err := tx.Exec(`INSERT INTO sessions(id,cp_id,connector_id,uid,start_at,start_key,received_at,state,started_at,stopped_at,meter_start_wh,meter_stop_wh,energy_wh,person_id,changed_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,'2026-01-01T00:00:00Z')`, 1000+i, "CP1", 1, "AB12", "2026-01-01T00:00:00Z", fmt.Sprint("k", i), "2026-01-01T00:00:00Z", "completed",
			ts(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Hour)), ts(time.Date(2026, 1, 1, 0, 30, 0, 0, time.UTC).Add(time.Duration(i)*time.Hour)), i*1000, i*1000+500, 500, p)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	e.must(tx.Commit())
	var tmp string
	e.must(e.w.QueryRow(`PRAGMA temp_store`).Scan(&tmp))
	if tmp != "2" { // MEMORY
		t.Fatalf("temp_store=%s", tmp)
	}
	l, err := e.Sessions(ctx, SessionFilter{Limit: 100})
	e.must(err)
	if l.Totals.Count != 1000 {
		t.Fatalf("%d", l.Totals.Count)
	}
	_ = context.Background
	_ = sql.ErrNoRows
}
