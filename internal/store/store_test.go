package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

type env struct {
	*Store
	t   *testing.T
	now time.Time
	dir string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	loc, _ := time.LoadLocation("Europe/Berlin")
	s, err := Open(dir, loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e := &env{Store: s, t: t, now: time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC), dir: dir}
	s.Now = func() time.Time { return e.now }
	if err := s.CreateCP(ctx, "CP1", "Garage"); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) person(name string) int64 {
	id, err := e.CreatePerson(ctx, PersonIn{Name: name})
	e.must(err)
	return id
}

// card is owned by the person from long ago, so test sessions at any date belong to them
func (e *env) card(uid string, person int64) int64 {
	now := e.now
	e.now = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	defer func() { e.now = now }()
	id, err := e.CreateCard(ctx, uid, "", "rfid", person, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	e.must(err)
	return id
}

func i64(v int64) *int64 { return &v }

// update and ignore edit the session as the operator saw it a moment ago
func (e *env) update(id int64, p SessionPatch) error {
	d, err := e.SessionDetail(ctx, id)
	if err != nil {
		return err
	}
	p.Version = d.Version
	return e.UpdateSession(ctx, id, p)
}

func (e *env) ignore(id int64) error {
	d, err := e.SessionDetail(ctx, id)
	if err != nil {
		return err
	}
	return e.IgnoreSession(ctx, id, d.Version)
}

func (e *env) price(scope string, ref int64, e4 *int64, from time.Time) {
	_, err := e.AddPrice(ctx, scope, ref, e4, from, "")
	e.must(err)
}

func (e *env) start(uid string, meter int64, at time.Time) StartOut {
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: uid, MeterStart: meter, TS: at, HasTS: true})
	e.must(err)
	return o
}

func (e *env) stop(id, meter int64, at time.Time) {
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: id, MeterStop: meter, TS: at, HasTS: true}))
}

func (e *env) session(id int64) Session {
	x, err := e.GetSession(ctx, id)
	e.must(err)
	return x
}

func (e *env) charge(uid string, from, to int64, at time.Time) int64 {
	o := e.start(uid, from, at)
	e.stop(o.ID, to, at.Add(time.Hour))
	return o.ID
}

func TestSchemaAndReopen(t *testing.T) {
	e := newEnv(t)
	var v int
	e.must(e.w.QueryRow("PRAGMA user_version").Scan(&v))
	if v != schemaVersion {
		t.Fatalf("user_version %d", v)
	}
	p := e.person("Anna")
	e.card("AB12", p)
	o := e.start("ab12", 1000, e.now)
	e.must(e.Close())
	s2, err := Open(e.dir, e.Loc)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	x, err := s2.GetSession(ctx, o.ID)
	if err != nil || x.State != "active" || x.PersonName != "Anna" {
		t.Fatalf("session after reopen: %+v %v", x, err)
	}
}

func TestStartStopIdempotent(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	a := e.start("AB12", 1000, e.now)
	b := e.start("ab12 ", 1000, e.now)
	if a.ID != b.ID {
		t.Fatalf("second start created %d != %d", b.ID, a.ID)
	}
	e.stop(a.ID, 6000, e.now.Add(time.Hour))
	e.stop(a.ID, 6000, e.now.Add(time.Hour))   // repeated stop changes nothing
	e.stop(a.ID, 9999, e.now.Add(2*time.Hour)) // a later, higher stop replaces a provisional one
	x := e.session(a.ID)
	if x.EnergyWh != 8999 || x.State != "completed" || x.NeedsReview || x.StopReason != "Local" {
		t.Fatalf("%+v", x)
	}
	l, _ := e.Sessions(ctx, SessionFilter{})
	if l.Totals.Count != 1 {
		t.Fatalf("count %d", l.Totals.Count)
	}
}

func TestSessionIDsRisingAndEpoch(t *testing.T) {
	e := newEnv(t)
	a := e.start("X1", 0, e.now)
	b := e.start("X2", 0, e.now) // same second: id bumped
	want := int64(e.now.Sub(idEpoch) / time.Second)
	if a.ID != want || b.ID != want+1 {
		t.Fatalf("ids %d %d want %d", a.ID, b.ID, want)
	}
}

func TestStopUnknownID(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 4242, MeterStop: 7000, TS: e.now, HasTS: true, UID: "ab12"}))
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 4242, MeterStop: 7000, TS: e.now, HasTS: true, UID: "ab12"})) // retry
	l, _ := e.Sessions(ctx, SessionFilter{})
	if l.Totals.Count != 1 {
		t.Fatalf("orphan stops created %d sessions", l.Totals.Count)
	}
	x := l.Items[0]
	if !x.NeedsReview || x.MeterStartWh != nil || x.EnergyWh != 0 || x.PersonName != "Anna" || x.State != "completed" {
		t.Fatalf("%+v", x)
	}
}

func TestStopZeroClosesTheOnlyOpenSession(t *testing.T) {
	e := newEnv(t)
	o := e.start("X1", 100, e.now)
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: -1, MeterStop: 600, TS: e.now.Add(time.Hour), HasTS: true}))
	if x := e.session(o.ID); x.State != "completed" || x.EnergyWh != 500 || x.NeedsReview {
		t.Fatalf("%+v", x)
	}
}

func TestLostStopThenRealStop(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	a := e.start("AB12", 1000, e.now)
	v := int64(3000)
	_, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: a.ID, HasTx: true, Samples: []Sample{{TS: e.now.Add(30 * time.Minute), HasTS: true, EnergyWh: &v}}})
	e.must(err)
	e.now = e.now.Add(2 * time.Hour)
	b := e.start("AB12", 3500, e.now) // new start: previous stop was lost
	x := e.session(a.ID)
	if x.State != "estimated" || !x.NeedsReview || x.EnergyWh != 2000 || !x.StoppedAt.Equal(e.now.Add(-90*time.Minute)) {
		t.Fatalf("%+v", x)
	}
	e.stop(a.ID, 3400, e.now.Add(-time.Hour)) // late real stop overrides the estimate
	x = e.session(a.ID)
	if x.State != "completed" || x.NeedsReview || x.EnergyWh != 2400 {
		t.Fatalf("%+v", x)
	}
	if e.session(b.ID).State != "active" {
		t.Fatal("new session must stay open")
	}
}

func TestLateStopKeptWhenBilled(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	a := e.start("AB12", 1000, e.now)
	e.must(e.AddMeterValuesQuick(a.ID, 2000, e.now.Add(10*time.Minute)))
	e.now = e.now.Add(time.Hour)
	e.start("AB12", 2000, e.now)
	// confirm the estimate, bill it, then the real stop arrives
	yes := true
	e.must(e.update(a.ID, SessionPatch{Reviewed: &yes}))
	_, err := e.CreateStatement(ctx, p, "2026-03-31", "")
	e.must(err)
	e.stop(a.ID, 2500, e.now)
	// the session is derived and shows the difference to its frozen line as late energy; the statement keeps its numbers
	x := e.session(a.ID)
	if x.EnergyWh != 1000 || x.State != "estimated" || x.NeedsReview || !x.Billed || x.RawWh != 1500 || x.LateEnergyWh == nil || *x.LateEnergyWh != 500 || *x.AmountCents != Amount(1000, 3000) {
		t.Fatalf("%+v", x)
	}
	st, _ := e.ListStatements(ctx, p)
	if s, _ := e.GetStatement(ctx, st[0].ID); s.TotalWh != 1000 || *s.Items[0].LateWh != 500 {
		t.Fatalf("%+v", s)
	}
	// cancelling the statement sends the session to review, so it cannot be billed wrongly again
	e.must(e.CancelStatement(ctx, st[0].ID))
	if x := e.session(a.ID); x.EnergyWh != 1500 || !x.NeedsReview || x.ReviewReasons[0] != "late-energy" || x.LateEnergyWh != nil {
		t.Fatalf("%+v", x)
	}
}

func (e *env) AddMeterValuesQuick(id, wh int64, at time.Time) error {
	_, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: id, HasTx: true, Samples: []Sample{{TS: at, HasTS: true, EnergyWh: &wh}}})
	return err
}

func TestSweepLostStopAfterAvailable(t *testing.T) {
	e := newEnv(t)
	a := e.start("X1", 100, e.now)
	e.must(e.AddMeterValuesQuick(a.ID, 900, e.now.Add(5*time.Minute)))
	e.now = e.now.Add(10 * time.Minute)
	e.must(e.SetStatus(ctx, "CP1", StatusIn{Connector: 1, Status: "Available"}))
	if n, _ := e.SweepLostStops(ctx); n != 0 {
		t.Fatal("swept too early")
	}
	e.now = e.now.Add(11 * time.Minute)
	if n, _ := e.SweepLostStops(ctx); n != 1 {
		t.Fatal("not swept")
	}
	if x := e.session(a.ID); x.State != "estimated" || x.EnergyWh != 800 {
		t.Fatalf("%+v", x)
	}
}

func TestBootDoesNotCloseResumedSession(t *testing.T) {
	e := newEnv(t)
	a := e.start("X1", 100, e.now)
	e.now = e.now.Add(time.Hour)
	e.must(e.Boot(ctx, "CP1", BootInfo{}))
	e.must(e.SetStatus(ctx, "CP1", StatusIn{Connector: 1, Status: "Charging"}))
	e.now = e.now.Add(30 * time.Minute)
	if n, _ := e.SweepLostStops(ctx); n != 0 {
		t.Fatal("resumed session closed")
	}
	_ = a
}

func TestTimestampsImplausible(t *testing.T) {
	e := newEnv(t)
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "X", MeterStart: 5, TS: time.Date(1970, 1, 1, 0, 0, 5, 0, time.UTC), HasTS: true})
	e.must(err)
	x := e.session(o.ID)
	if !x.NeedsReview || !x.StartedAt.Equal(e.now) {
		t.Fatalf("%+v", x)
	}
	o2, _ := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 2, UID: "X", MeterStart: 5, TS: e.now.Add(48 * time.Hour), HasTS: true})
	if !e.session(o2.ID).NeedsReview {
		t.Fatal("future timestamp not flagged")
	}
}

func TestNegativeEnergy(t *testing.T) {
	e := newEnv(t)
	o := e.start("X", 5000, e.now)
	e.stop(o.ID, 4500, e.now.Add(time.Hour))
	if x := e.session(o.ID); !x.NeedsReview || x.EnergyWh != 0 {
		t.Fatalf("%+v", x)
	}
}

func TestAuthorize(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	r, _ := e.Authorize(ctx, " ab12 ", "CP1")
	if r.Status != "Accepted" || r.Parent != ParentTag(p) {
		t.Fatalf("%+v", r)
	}
	if r, _ = e.Authorize(ctx, "ZZ", "CP1"); r.Status != "Invalid" {
		t.Fatal("unknown card accepted")
	}
	rej, _ := e.RejectedTags(ctx)
	if len(rej) != 1 || rej[0].UID != "ZZ" {
		t.Fatalf("%+v", rej)
	}
	// second card of the same person shares the parent tag
	e.card("CD34", p)
	r2, _ := e.Authorize(ctx, "CD34", "CP1")
	if r2.Parent != r.Parent && r2.Parent != ParentTag(p) {
		t.Fatal("parent differs")
	}
	e.must(e.UpdateCard(ctx, 1, CardPatch{Status: ptr("blocked")}))
	if r, _ = e.Authorize(ctx, "AB12", "CP1"); r.Status != "Blocked" {
		t.Fatalf("blocked card: %s", r.Status)
	}
	e.must(e.UpdateCard(ctx, 1, CardPatch{Status: ptr("active"), ValidUntil: Opt[string]{true, ptr("2026-03-09")}}))
	if r, _ = e.Authorize(ctx, "AB12", "CP1"); r.Status != "Expired" {
		t.Fatalf("expired card: %s", r.Status)
	}
	e.must(e.UpdateCard(ctx, 1, CardPatch{ValidUntil: Opt[string]{true, ptr("2026-03-10")}})) // valid through that day
	if r, _ = e.Authorize(ctx, "AB12", "CP1"); r.Status != "Accepted" || r.Expiry == nil {
		t.Fatalf("valid_until day inclusive: %+v", r)
	}
	e.must(e.UpdatePerson(ctx, p, PersonPatch{Active: new(bool)}))
	if r, _ = e.Authorize(ctx, "AB12", "CP1"); r.Status != "Blocked" {
		t.Fatal("inactive person accepted")
	}
}

func ptr[T any](v T) *T { return &v }

func TestStartStoredEvenWhenRejected(t *testing.T) {
	e := newEnv(t)
	o := e.start("NOBODY", 10, e.now)
	if o.Auth.Status != "Invalid" || o.ID == 0 {
		t.Fatalf("%+v", o)
	}
	if x := e.session(o.ID); x.PersonID != nil {
		t.Fatal("person set for unknown card")
	}
}

func TestMonthlyLimitAndDST(t *testing.T) {
	e := newEnv(t)
	lim := int64(10000)
	p, err := e.CreatePerson(ctx, PersonIn{Name: "Ben", MonthlyLimitWh: &lim})
	e.must(err)
	e.card("B1", p)
	// session on 31 March 23:30 UTC (= 1 April 01:30 CEST) belongs to April in Berlin
	e.now = time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	e.charge("B1", 0, 9000, time.Date(2026, 3, 31, 23, 30, 0, 0, time.UTC))
	if r, _ := e.Authorize(ctx, "B1", "CP1"); r.Status != "Accepted" {
		t.Fatalf("under limit: %+v", r)
	}
	e.charge("B1", 9000, 10500, e.now.Add(-time.Hour))
	if r, _ := e.Authorize(ctx, "B1", "CP1"); r.Status != "Blocked" || r.Reason != "monthly limit reached" {
		t.Fatalf("over limit: %+v", r)
	}
	e.now = time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC) // new month: free again
	if r, _ := e.Authorize(ctx, "B1", "CP1"); r.Status != "Accepted" {
		t.Fatalf("next month: %+v", r)
	}
	a, b := e.monthBounds(time.Date(2026, 3, 29, 12, 0, 0, 0, time.UTC)) // DST starts on 29 March
	if b.Sub(a) != 31*24*time.Hour-time.Hour {
		t.Fatalf("March in Berlin has 743 h, got %v", b.Sub(a))
	}
}

func TestLimitTriggersRemoteStopOnce(t *testing.T) {
	e := newEnv(t)
	lim := int64(1000)
	p, _ := e.CreatePerson(ctx, PersonIn{Name: "Ben", MonthlyLimitWh: &lim})
	e.card("B1", p)
	o := e.start("B1", 0, e.now)
	var n int
	for i, wh := range []int64{500, 1200, 1500} {
		out, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: o.ID, HasTx: true, Samples: []Sample{{TS: e.now.Add(time.Duration(i+1) * time.Minute), HasTS: true, EnergyWh: i64(wh)}}})
		e.must(err)
		if out.RemoteStop {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("remote stop requested %d times", n)
	}
}

func TestGapDetection(t *testing.T) {
	e := newEnv(t)
	a := e.charge("X", 0, 5000, e.now)
	b := e.charge("X", 5050, 6000, e.now.Add(3*time.Hour)) // 50 Wh: tolerated
	c := e.charge("X", 9000, 9500, e.now.Add(6*time.Hour)) // 3000 Wh unaccounted
	d := e.charge("X", 100, 600, e.now.Add(9*time.Hour))   // register restarted: no gap
	_ = a
	if e.session(b).GapBeforeWh != nil || e.session(d).GapBeforeWh != nil {
		t.Fatal("false gap")
	}
	if g := e.session(c).GapBeforeWh; g == nil || *g != 3000 {
		t.Fatalf("gap %v", g)
	}
}

func TestMeterValuesMonotonicAndPower(t *testing.T) {
	e := newEnv(t)
	o := e.start("X", 1000, e.now)
	e.must(e.AddMeterValuesQuick(o.ID, 2000, e.now.Add(10*time.Minute)))
	e.must(e.AddMeterValuesQuick(o.ID, 1500, e.now.Add(5*time.Minute))) // late value must not lower the last reading
	x := e.session(o.ID)
	if *x.LastMeterWh != 2000 || x.EnergyWh != 1000 {
		t.Fatalf("%+v", x)
	}
	d, _ := e.SessionDetail(ctx, o.ID)
	var withPower int
	for _, m := range d.Meter {
		if m.PowerW != nil {
			withPower++
		}
	}
	if withPower == 0 {
		t.Fatal("power not derived from energy deltas")
	}
	// readings without a transaction id are no facts: they attach to nothing
	out, _ := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, Samples: []Sample{{TS: e.now.Add(20 * time.Minute), HasTS: true, EnergyWh: i64(3000)}}})
	if out.SessionID != 0 || *e.session(o.ID).LastMeterWh != 2000 {
		t.Fatalf("a reading without a transaction id changed the session: %+v", e.session(o.ID))
	}
	// a positive transaction id that we do not know is never attached to another session
	out, _ = e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: 99, HasTx: true, Samples: []Sample{{TS: e.now.Add(21 * time.Minute), HasTS: true, EnergyWh: i64(9000)}}})
	if out.SessionID != 0 || !out.Unmatched || *e.session(o.ID).LastMeterWh != 2000 {
		t.Fatalf("%+v", out)
	}
}

func TestPricePrecedenceAndHistory(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	c := e.card("AB12", p)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e.price("default", 0, i64(3000), t0)
	id := e.charge("AB12", 0, 10000, time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC))
	if x := e.session(id); *x.PriceE4 != 3000 || *x.AmountCents != 300 || x.PriceSource != "default" {
		t.Fatalf("%+v", x)
	}
	e.price("person", p, i64(2000), t0)
	e.price("card", c, i64(1000), time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC))
	if x := e.session(id); *x.PriceE4 != 2000 { // card price starts after the session
		t.Fatalf("person price expected: %+v", x)
	}
	id2 := e.charge("AB12", 10000, 20000, time.Date(2026, 3, 6, 8, 0, 0, 0, time.UTC))
	if x := e.session(id2); *x.PriceE4 != 1000 || x.PriceSource != "card" {
		t.Fatalf("card price expected: %+v", x)
	}
	e.price("card", c, nil, time.Date(2026, 3, 7, 0, 0, 0, 0, time.UTC)) // ends the override
	id3 := e.charge("AB12", 20000, 30000, time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC))
	if x := e.session(id3); *x.PriceE4 != 2000 || x.PriceSource != "person" {
		t.Fatalf("person price expected after override ended: %+v", x)
	}
	// a later price with an earlier "valid from" re-prices unbilled sessions
	e.price("default", 0, i64(4000), time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC))
	if x := e.session(id); *x.PriceE4 != 2000 {
		t.Fatal("older default must not override newer person price")
	}
}

func TestNoPrice(t *testing.T) {
	e := newEnv(t)
	id := e.charge("X", 0, 1000, e.now)
	if x := e.session(id); x.AmountCents != nil {
		t.Fatal("amount without price")
	}
	l, _ := e.Sessions(ctx, SessionFilter{})
	if l.Totals.NoPrice != 1 {
		t.Fatal("no_price not counted")
	}
}

func TestRounding(t *testing.T) {
	cases := []struct{ wh, e4, want int64 }{
		{18420, 3436, 633}, // 632.9
		{1, 3436, 0},
		{1455, 1000, 15}, // 14.55 -> half up
		{1450, 1000, 15}, // 14.50 -> half up
		{1449, 1000, 14},
		{0, 3436, 0},
		{50000, 100000, 50000},
	}
	for _, c := range cases {
		if got := Amount(c.wh, c.e4); got != c.want {
			t.Errorf("Amount(%d,%d)=%d want %d", c.wh, c.e4, got, c.want)
		}
	}
}

func TestStatementFreezeCancelAndReadOnly(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(3436), e.now.AddDate(-1, 0, 0))
	s1 := e.charge("AB12", 0, 18420, e.now)
	review := e.start("AB12", 18420, e.now.Add(5*time.Hour)) // still active: not billable
	_ = review
	pv, err := e.PreviewStatement(ctx, p, "2026-03-10")
	e.must(err)
	if len(pv.Items) != 1 || pv.TotalCents != 633 {
		t.Fatalf("%+v", pv)
	}
	st, err := e.CreateStatement(ctx, p, "2026-03-10", "")
	e.must(err)
	if st.Number != "2026-001" || st.TotalCents != 633 || st.Count != 1 {
		t.Fatalf("%+v", st)
	}
	// price change afterwards leaves the statement and the billed session unchanged
	e.price("default", 0, i64(9999), e.now.AddDate(-2, 0, 0))
	e.price("person", p, i64(9999), e.now.AddDate(-2, 0, 0))
	st2, _ := e.GetStatement(ctx, st.ID)
	if st2.TotalCents != 633 || st2.Items[0].AmountCents != 633 || st2.Items[0].PriceE4 != 3436 {
		t.Fatalf("statement changed: %+v", st2)
	}
	if x := e.session(s1); *x.AmountCents != 633 || !x.Billed {
		t.Fatalf("%+v", x)
	}
	// billed sessions are read-only, also at DB level
	if err := e.update(s1, SessionPatch{Note: ptr("x")}); err == nil {
		t.Fatal("billed session edited")
	}
	if _, err := e.CreateStatement(ctx, p, "2026-03-10", ""); err == nil {
		t.Fatal("billed twice")
	}
	e.must(e.SetPaid(ctx, st.ID, true))
	e.must(e.SetPaid(ctx, st.ID, false))
	e.must(e.CancelStatement(ctx, st.ID))
	if c, _ := e.GetStatement(ctx, st.ID); c.Status != "cancelled" || len(c.Items) != 1 {
		t.Fatalf("%+v", c)
	}
	if e.SetPaid(ctx, st.ID, true) == nil {
		t.Fatal("cancelled statement marked paid")
	}
	st3, err := e.CreateStatement(ctx, p, "2026-03-10", "") // freed session is billable again, now at the new price
	e.must(err)
	if st3.Number != "2026-002" || st3.TotalCents != Amount(18420, 9999) {
		t.Fatalf("%+v", st3)
	}
}

func TestStatementExcludesReviewAndNoPrice(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.charge("AB12", 0, 1000, e.now) // no price yet
	pv, _ := e.PreviewStatement(ctx, p, "2026-03-10")
	if pv.ExcludedNoPrice != 1 || len(pv.Items) != 0 {
		t.Fatalf("%+v", pv)
	}
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	o := e.start("AB12", 1000, e.now.Add(3*time.Hour))
	e.stop(o.ID, 100, e.now.Add(4*time.Hour)) // negative -> review
	pv, _ = e.PreviewStatement(ctx, p, "2026-03-10")
	if pv.ExcludedReview != 1 || len(pv.Items) != 1 {
		t.Fatalf("%+v", pv)
	}
	if _, err := e.CreateStatement(ctx, p, "2026-03-09", ""); err == nil {
		t.Fatal("empty statement created")
	}
}

func TestNoDoubleBillingConcurrent(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(3000), e.now.AddDate(-1, 0, 0))
	for i := int64(0); i < 5; i++ {
		e.charge("AB12", i*1000, i*1000+1000, e.now.Add(time.Duration(i)*3*time.Hour))
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.CreateStatement(ctx, p, "2026-03-31", ""); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d statements created", ok)
	}
	var n int
	e.must(e.r.QueryRow(`SELECT count(*) FROM sessions WHERE statement_id IS NOT NULL`).Scan(&n))
	if n != 5 {
		t.Fatalf("%d billed", n)
	}
}

func TestSessionCorrection(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 77, MeterStop: 9000, TS: e.now, HasTS: true}))
	l, _ := e.Sessions(ctx, SessionFilter{})
	id := l.Items[0].ID
	if err := e.update(id, SessionPatch{PersonID: Opt[int64]{true, &p}}); err != nil {
		t.Fatal(err)
	}
	if !e.session(id).NeedsReview {
		t.Fatal("assigning a person must not clear the review flag")
	}
	e.must(e.update(id, SessionPatch{Reviewed: ptr(true), MeterStartWh: Opt[int64]{true, i64(4000)}, StartedAt: ptr("2026-03-10T10:00:00Z")}))
	x := e.session(id)
	if x.NeedsReview || x.EnergyWh != 5000 {
		t.Fatalf("%+v", x)
	}
	// a typo stays correctable after the review was closed
	e.must(e.update(id, SessionPatch{MeterStartWh: Opt[int64]{true, i64(4500)}}))
	if x := e.session(id); x.NeedsReview || x.EnergyWh != 4500 {
		t.Fatalf("%+v", x)
	}
	ch, _ := e.Changes(ctx, "session", itoa(id), 10)
	if len(ch) != 3 || !strings.Contains(string(ch[0].Detail), "before") {
		t.Fatalf("changes %+v", ch)
	}
}

func TestPeopleCardsRules(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	if _, err := e.CreatePerson(ctx, PersonIn{Name: "anna"}); err == nil {
		t.Fatal("duplicate name")
	}
	e.card("AB12", p)
	if _, err := e.CreateCard(ctx, "ab12", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("duplicate uid (case-insensitive)")
	}
	if _, err := e.CreateCard(ctx, strings.Repeat("A", 21), "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("uid > 20")
	}
	d, err := e.CreateDigital(ctx, p, "App")
	e.must(err)
	if len(d.UID) != 16 || d.UID[0] != 'D' || d.Kind != "digital" {
		t.Fatalf("%+v", d)
	}
	// reassigning a card does not touch old sessions
	q := e.person("Ben")
	id := e.charge("AB12", 0, 1000, e.now)
	e.now = e.now.Add(3 * time.Hour)
	e.must(e.UpdateCard(ctx, 1, CardPatch{PersonID: &q}))
	if e.session(id).PersonName != "Anna" {
		t.Fatal("old session changed")
	}
	// archived card is revived by creating it again
	arch := true
	e.must(e.UpdateCard(ctx, 1, CardPatch{Archived: &arch}))
	if r, _ := e.Authorize(ctx, "AB12", "CP1"); r.Status != "Invalid" {
		t.Fatal("archived card accepted")
	}
	if _, err := e.CreateCard(ctx, "AB12", "", "rfid", p, nil, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func TestCPRules(t *testing.T) {
	e := newEnv(t)
	e.must(e.UpdateCP(ctx, "CP1", CPPatch{Password: ptr("s3cret")}))
	if k, ok := e.CheckPassword(ctx, "CP1", "s3cret", true); !k || !ok {
		t.Fatal("good password rejected")
	}
	if _, ok := e.CheckPassword(ctx, "CP1", "nope", true); ok {
		t.Fatal("bad password accepted")
	}
	if _, ok := e.CheckPassword(ctx, "CP1", "", false); ok {
		t.Fatal("missing password accepted")
	}
	if k, _ := e.CheckPassword(ctx, "NOPE", "", false); k {
		t.Fatal("unknown id known")
	}
	e.charge("X", 0, 1, e.now)
	if e.DeleteCP(ctx, "CP1") == nil {
		t.Fatal("deleted a charger with sessions")
	}
	for i := 0; i < 25; i++ {
		e.now = e.now.Add(time.Second)
		e.must(e.NoteUnknownCP(ctx, "U"+string(rune('A'+i)), "1.2.3.4"))
	}
	if u, _ := e.UnknownCPs(ctx); len(u) != 20 {
		t.Fatalf("%d unknown ids kept", len(u))
	}
}

func TestLogRetention(t *testing.T) {
	e := newEnv(t)
	e.LogFrame(ctx, "CP1", "in", "MeterValues", "1", "[]")
	e.LogFrame(ctx, "CP1", "in", "StartTransaction", "2", "[]")
	e.LogFrame(ctx, "CP1", "out", "StartTransaction", "2", "[]")
	e.now = e.now.AddDate(0, 0, 100)
	n, err := e.PruneLog(ctx, 90)
	e.must(err)
	l, _ := e.Log(ctx, "CP1", "", 10)
	if n != 1 || len(l) != 2 {
		t.Fatalf("pruned %d, left %d", n, len(l))
	}
}

func TestQuickCheckRefusesGarbage(t *testing.T) {
	dir := t.TempDir()
	if err := writeGarbage(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, time.UTC); err == nil {
		t.Fatal("opened a corrupt database")
	}
}

func TestOtherSchemaRefused(t *testing.T) {
	for _, v := range []int{schemaVersion - 1, schemaVersion + 1} {
		e := newEnv(t)
		_, err := e.w.Exec(fmt.Sprintf("PRAGMA user_version=%d", v))
		e.must(err)
		e.must(e.Close())
		if _, err := Open(e.dir, time.UTC); err == nil {
			t.Fatalf("opened schema %d", v)
		}
	}
}

var _ = sql.ErrNoRows

func TestLogCompactsAndKeepsMeterValuesAWeek(t *testing.T) {
	e := newEnv(t)
	e.LogFrame(ctx, "CP1", "in", "MeterValues", "1", "[2,\"1\",\"MeterValues\",\n  {\"a\": 1}\n]")
	e.LogFrame(ctx, "CP1", "in", "Authorize", "2", "[]")
	if l, _ := e.Log(ctx, "CP1", "MeterValues", 5); l[0].Payload != `[2,"1","MeterValues",{"a":1}]` {
		t.Fatalf("%q", l[0].Payload)
	}
	e.now = e.now.AddDate(0, 0, 8)
	n, err := e.PruneLog(ctx, 90)
	e.must(err)
	if l, _ := e.Log(ctx, "CP1", "", 10); n != 1 || len(l) != 1 || l[0].Action != "Authorize" {
		t.Fatalf("pruned %d, left %+v", n, l)
	}
}

func TestStopFromPreviousBackendIsIgnored(t *testing.T) {
	e := newEnv(t) // CP1 is created at e.now
	old := e.now.Add(-72 * time.Hour)
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 132, MeterStop: 5000, TS: old, HasTS: true, UID: "AB12", Reason: "PowerLoss", LogID: 7}))
	if l, _ := e.Sessions(ctx, SessionFilter{}); l.Totals.Count != 0 {
		t.Fatal("a session was created")
	}
	var n int
	e.r.QueryRow(`SELECT count(*) FROM changes WHERE action='stop from a previous backend ignored'`).Scan(&n)
	if n != 1 {
		t.Fatalf("changes %d", n)
	}
	// a stop after the charger was added stays an orphan session for review
	e.now = e.now.Add(time.Hour)
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: 133, MeterStop: 5000, TS: e.now, HasTS: true, Reason: "Local"}))
	l, _ := e.Sessions(ctx, SessionFilter{})
	if l.Totals.Count != 1 || !l.Items[0].NeedsReview {
		t.Fatalf("%+v", l)
	}
	e.must(e.ignore(l.Items[0].ID))
	x := e.session(l.Items[0].ID)
	if x.NeedsReview || x.EnergyWh != 0 {
		t.Fatalf("%+v", x)
	}
	if err := e.ignore(l.Items[0].ID); err == nil {
		t.Fatal("ignored twice")
	}
}

func TestStartWithoutTimestampRetransmission(t *testing.T) {
	e := newEnv(t)
	start := func() StartOut {
		o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "AB12", MeterStart: 1000})
		e.must(err)
		return o
	}
	a := start()
	if b := start(); b.ID != a.ID {
		t.Fatal("retransmission of an active session created a new one")
	}
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: a.ID, MeterStop: 2000, TS: e.now.Add(time.Hour), HasTS: true}))
	e.now = e.now.Add(2 * time.Hour)
	c := start()
	if c.ID == a.ID {
		t.Fatal("a new charge was taken for the completed one")
	}
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: c.ID, MeterStop: 3000, TS: e.now.Add(time.Hour), HasTS: true}))
	if x := e.session(c.ID); x.State != "completed" || x.EnergyWh != 2000 {
		t.Fatalf("%+v", x)
	}
}

func TestSweepWaitsAfterReconnect(t *testing.T) {
	e := newEnv(t)
	a := e.start("X1", 100, e.now)
	e.now = e.now.Add(time.Minute)
	e.must(e.SetStatus(ctx, "CP1", StatusIn{Connector: 1, Status: "Available"}))
	e.now = e.now.Add(30 * time.Minute)
	e.must(e.Seen(ctx, "CP1", "10.0.0.1")) // reconnect: the queued stop is still on its way
	if n, _ := e.SweepLostStops(ctx); n != 0 {
		t.Fatal("swept right after the reconnect")
	}
	e.now = e.now.Add(11 * time.Minute)
	if n, _ := e.SweepLostStops(ctx); n != 1 {
		t.Fatalf("not swept after 10 minutes, state %s", e.session(a.ID).State)
	}
}

// a start that is replayed after the card expired was authorized when it happened
func TestReplayedStartIsAuthorizedAtItsTime(t *testing.T) {
	e := newEnv(t)
	c := e.card("AB12", e.person("Anna"))
	e.must(e.UpdateCard(ctx, c, CardPatch{ValidUntil: Opt[string]{true, ptr("2026-03-09")}}))
	e.now = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	o := e.start("AB12", 0, time.Date(2026, 3, 9, 10, 0, 0, 0, time.UTC))
	if o.Auth.Status != "Accepted" || e.count(`SELECT count(*) FROM events WHERE type='card.rejected'`) != 0 {
		t.Fatalf("%+v", o.Auth)
	}
	if o = e.start("AB12", 5, e.now.Add(-time.Minute)); o.Auth.Status != "Expired" {
		t.Fatalf("a start after the expiry: %+v", o.Auth)
	}
}
