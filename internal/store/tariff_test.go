package store

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

var tt0 = time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)

func rin(at time.Time, d time.Duration, v float64) RateIn {
	end := at.Add(d)
	return RateIn{Start: at, End: &end, Value: v}
}

func (e *env) put(in ...RateIn) TariffPut {
	e.t.Helper()
	r, err := e.PutTariff(ctx, in)
	e.must(err)
	return r
}

func (e *env) putErr(in ...RateIn) string {
	e.t.Helper()
	_, err := e.PutTariff(ctx, in)
	if err == nil {
		e.t.Fatal("accepted")
	}
	if se, ok := err.(*Err); !ok || se.Code != 400 {
		e.t.Fatalf("%v", err)
	}
	return err.Error()
}

// tcharge runs a session with readings at the given offsets from the start.
func (e *env) tcharge(uid string, start time.Time, ms int64, dur time.Duration, stop int64, rd map[time.Duration]int64) int64 {
	o := e.start(uid, ms, start)
	for d, wh := range rd {
		e.must(e.AddMeterValuesQuick(o.ID, wh, start.Add(d)))
	}
	e.stop(o.ID, stop, start.Add(dur))
	return o.ID
}

func (e *env) tariffEnv() (card int64) {
	e.now = tt0.Add(24 * time.Hour)
	e.card("T1", e.person("Tina"))
	return 0
}

func TestTwoRatesInOneSession(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.price("default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.put(rin(tt0, time.Hour, 0.20), rin(tt0.Add(time.Hour), time.Hour, 0.40))
	// no readings in between (backend was down): the energy flows evenly, 5 kWh in each hour
	id := e.tcharge("T1", tt0, 1000, 2*time.Hour, 11000, nil)
	x := e.session(id)
	if x.PriceSource != "tariff" || *x.AmountCents != 300 || *x.PriceE4 != 3000 {
		t.Fatalf("%+v %d", x, *x.AmountCents)
	}
	// the same with a reading that says most energy came in the cheap hour: 8 kWh cheap, 2 kWh expensive
	id = e.tcharge("T1", tt0.Add(10*time.Minute), 11000, 100*time.Minute, 21000, map[time.Duration]int64{50 * time.Minute: 19000})
	// 10:10..11:00 (50 min) 8 kWh, 11:00..11:50 2 kWh evenly: 8000*2000 + 2000*4000 = 24e6 -> 240 ct
	if x = e.session(id); *x.AmountCents != 240 || *x.PriceE4 != 2400 {
		t.Fatalf("%+v", x)
	}
}

func TestLongSessionOnlyChargesEarly(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.price("default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	var in []RateIn
	for h := 0; h < 24; h++ {
		in = append(in, rin(tt0.Add(time.Duration(h)*time.Hour), time.Hour, 0.10+float64(h)/100))
	}
	e.put(in...)
	// 8 kWh in the first hour, 2 kWh in the second, then the car is full until the cable is pulled 21 hours later
	id := e.tcharge("T1", tt0, 0, 21*time.Hour, 10000, map[time.Duration]int64{time.Hour: 8000, 2 * time.Hour: 10000, 20 * time.Hour: 10000})
	x := e.session(id)
	if want := (8000*1000 + 2000*1100 + 50000) / 100000; *x.AmountCents != int64(want) || *x.PriceE4 != 1020 {
		t.Fatalf("%d %d", *x.AmountCents, *x.PriceE4)
	}
}

func TestHourlyAndQuarterHourRatesAgree(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.put(rin(tt0, time.Hour, 0.30))
	a := e.tcharge("T1", tt0.Add(5*time.Minute), 0, 50*time.Minute, 10000, nil)
	var q []RateIn
	for i := 0; i < 4; i++ {
		q = append(q, rin(tt0.Add(time.Duration(i)*15*time.Minute), 15*time.Minute, 0.30))
	}
	if r := e.put(q...); r.Changed != 0 {
		t.Fatalf("same price in other pieces changed %d", r.Changed)
	}
	if x := e.session(a); *x.AmountCents != 300 || *x.PriceE4 != 3000 {
		t.Fatalf("%+v", x)
	}
	// a different quarter splits the hour
	if r := e.put(rin(tt0.Add(15*time.Minute), 15*time.Minute, 0.50)); r.Changed != 1 {
		t.Fatalf("%+v", r)
	}
	l, _ := e.Tariff(ctx, &tt0, nil)
	if len(l.Rates) != 3 || l.Rates[0].E4 != 3000 || l.Rates[1].E4 != 5000 || l.Rates[2].E4 != 3000 || !l.Rates[2].End.Equal(tt0.Add(time.Hour)) {
		t.Fatalf("%+v", l.Rates)
	}
	// 10:05..10:55 evenly 10 kWh = 12 Wh/... 10:15-10:30 is 15 of 50 min: 3000 Wh at 0.50, 7000 at 0.30
	if x := e.session(a); *x.AmountCents != (3000*5000+7000*3000+50000)/100000 {
		t.Fatalf("%d", *x.AmountCents)
	}
}

func TestGapsUseDefaultPrice(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.put(rin(tt0, time.Hour, 0.20))
	// no default price: energy outside of the rates has no price, the session is not billable
	id := e.tcharge("T1", tt0, 0, 2*time.Hour, 10000, nil)
	if x := e.session(id); x.AmountCents != nil || x.PriceE4 != nil || x.Billable() {
		t.Fatalf("%+v", x)
	}
	e.price("default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	// 5 kWh at 0.20 and 5 kWh at 0.30
	if x := e.session(id); *x.AmountCents != 250 || *x.PriceE4 != 2500 || x.PriceSource != "tariff" || !x.Billable() {
		t.Fatalf("%+v", x)
	}
	// rates that cover none of the energy: the default price
	id = e.tcharge("T1", tt0.Add(5*time.Hour), 10000, time.Hour, 20000, nil)
	if x := e.session(id); x.PriceSource != "default" || *x.PriceE4 != 3000 {
		t.Fatalf("%+v", x)
	}
}

func TestCardAndPersonPriceBeatTariff(t *testing.T) {
	e := newEnv(t)
	p := e.person("Pia")
	c := e.card("T1", p)
	e.now = tt0.Add(24 * time.Hour)
	e.price("default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.put(rin(tt0, 3*time.Hour, 0.10))
	e.price("person", p, i64(2000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	id := e.tcharge("T1", tt0, 0, time.Hour, 10000, nil)
	if x := e.session(id); x.PriceSource != "person" || *x.PriceE4 != 2000 || *x.AmountCents != 200 {
		t.Fatalf("%+v", x)
	}
	e.price("card", c, i64(1500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	if x := e.session(id); x.PriceSource != "card" || *x.AmountCents != 150 {
		t.Fatalf("%+v", x)
	}
}

func TestNegativeRates(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.put(rin(tt0, time.Hour, -0.05))
	id := e.tcharge("T1", tt0, 0, time.Hour, 10000, nil)
	if x := e.session(id); *x.AmountCents != -50 || *x.PriceE4 != -500 || x.PriceSource != "tariff" {
		t.Fatalf("%+v", x)
	}
	// half a cent: -0.5 rounds up to 0, -0.50001 to -1
	for _, c := range []struct{ total, want int64 }{{-50000, 0}, {-50001, -1}, {-150000, -1}, {-150001, -2}, {50000, 1}, {49999, 0}, {0, 0}} {
		if got := cents(c.total); got != c.want {
			t.Fatalf("cents(%d)=%d want %d", c.total, got, c.want)
		}
	}
	if got := Amount(10, -500); got != 0 { // -0.05 ct
		t.Fatal(got)
	}
	cur := Currencies[0]
	if cur.Format(-5) != "-0.05 €" || Currencies[2].Format(-150) != "-$1.50" || cur.Format(-1234) != "-12.34 €" {
		t.Fatal(cur.Format(-5), Currencies[2].Format(-150))
	}
}

func TestZeroEnergyShowsRateOfStart(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.put(rin(tt0, time.Hour, 0.28))
	id := e.tcharge("T1", tt0.Add(time.Minute), 500, time.Minute, 500, nil)
	if x := e.session(id); x.PriceSource != "tariff" || *x.PriceE4 != 2800 || *x.AmountCents != 0 {
		t.Fatalf("%+v", x)
	}
}

func TestCorrectionsKeepTheSum(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.put(rin(tt0, time.Hour, 0.20), rin(tt0.Add(time.Hour), time.Hour, 0.40))
	id := e.tcharge("T1", tt0, 0, 2*time.Hour, 10000, map[time.Duration]int64{time.Hour: 5000})
	// the stop reading is corrected below a reading: nothing may be charged above the end
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(4000)}}))
	x := e.session(id)
	if x.EnergyWh != 4000 || x.tar.wh != 4000 || *x.PriceE4 > 2000 {
		t.Fatalf("%+v %+v", x, x.tar)
	}
	// a corrected start above the first readings
	e.must(e.update(id, SessionPatch{MeterStopWh: Opt[int64]{true, i64(10000)}, MeterStartWh: Opt[int64]{true, i64(2000)}}))
	if x = e.session(id); x.EnergyWh != 8000 || x.tar.wh != 8000 {
		t.Fatalf("%+v %+v", x, x.tar)
	}
	// a corrected start time moves the session out of the rates: the default price
	e.price("default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.must(e.update(id, SessionPatch{StartedAt: ptr(tt0.Add(-5 * time.Hour).Format(time.RFC3339)), StoppedAt: ptr(tt0.Add(-4 * time.Hour).Format(time.RFC3339))}))
	if x = e.session(id); x.tar.wh != 0 || x.PriceSource != "default" {
		t.Fatalf("%+v %+v", x, x.tar)
	}
}

func TestRelativeMeterReadings(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.put(rin(tt0, time.Hour, 0.20), rin(tt0.Add(time.Hour), time.Hour, 0.40))
	// the charger counts per transaction: readings start at 0 although the meter starts at 50 kWh
	id := e.tcharge("T1", tt0, 50000, 2*time.Hour, 60000, map[time.Duration]int64{time.Hour: 8000})
	x := e.session(id)
	if x.EnergyWh != 10000 || x.tar.wh != 10000 || *x.AmountCents != (8000*2000+2000*4000+50000)/100000 {
		t.Fatalf("%+v %+v", x, x.tar)
	}
}

func TestRunningSessionAverageMovesButNoteEditWorks(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.now = tt0
	e.put(rin(tt0, time.Hour, 0.20), rin(tt0.Add(time.Hour), time.Hour, 0.40))
	o := e.start("T1", 0, tt0)
	e.now = tt0.Add(30 * time.Minute)
	e.must(e.AddMeterValuesQuick(o.ID, 3000, e.now))
	d, err := e.SessionDetail(ctx, o.ID)
	e.must(err)
	if d.PriceSource != "tariff" || *d.PriceE4 != 2000 {
		t.Fatalf("%+v", d.Session)
	}
	e.now = tt0.Add(90 * time.Minute)
	e.must(e.AddMeterValuesQuick(o.ID, 9000, e.now)) // the average moved
	if x := e.session(o.ID); *x.PriceE4 == 2000 {
		t.Fatal("average did not move")
	}
	e.must(e.UpdateSession(ctx, o.ID, SessionPatch{Version: d.Version, Note: ptr("garage")}))
	// while the stale version of a finished session still fails
	e.stop(o.ID, 9000, e.now)
	d2, _ := e.SessionDetail(ctx, o.ID)
	e.must(e.AddMeterValuesQuick(o.ID, 9000, e.now.Add(time.Second)))
	e.put(rin(tt0, time.Hour, 0.90))
	if err := e.UpdateSession(ctx, o.ID, SessionPatch{Version: d2.Version, Note: ptr("x")}); err == nil {
		t.Fatal("a changed price of a finished session must fail the edit")
	}
}

func TestStatementFreezesTariffPrice(t *testing.T) {
	e := newEnv(t)
	p := e.person("Sam")
	e.card("T1", p)
	e.now = tt0.Add(24 * time.Hour)
	e.put(rin(tt0, time.Hour, 0.20), rin(tt0.Add(time.Hour), time.Hour, 0.40))
	id := e.tcharge("T1", tt0, 0, 2*time.Hour, 10000, nil)
	st, err := e.CreateStatement(ctx, p, "2026-03-11", "")
	e.must(err)
	if st.TotalCents != 300 || st.Items[0].PriceE4 != 3000 {
		t.Fatalf("%+v", st)
	}
	e.put(rin(tt0, 2*time.Hour, 1.00)) // later change
	if x := e.session(id); !x.Billed || *x.AmountCents != 300 || *x.PriceE4 != 3000 || x.PriceSource != "statement" {
		t.Fatalf("%+v", x)
	}
	if st2, _ := e.GetStatement(ctx, st.ID); st2.TotalCents != 300 {
		t.Fatalf("%+v", st2)
	}
	e.must(e.CancelStatement(ctx, st.ID))
	if x := e.session(id); x.Billed || *x.AmountCents != 1000 || *x.PriceE4 != 10000 || x.PriceSource != "tariff" {
		t.Fatalf("cancel must use today's prices: %+v", x)
	}
}

func TestPutIsIdempotent(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	in := []RateIn{rin(tt0, time.Hour, 0.20), rin(tt0.Add(time.Hour), time.Hour, 0.40)}
	if r := e.put(in...); r.Changed != 2 || !r.Until.Equal(tt0.Add(2*time.Hour)) {
		t.Fatalf("%+v", r)
	}
	n := e.count(`SELECT count(*) FROM changes WHERE entity='tariff'`)
	if n != 1 {
		t.Fatal(n)
	}
	var v1 int
	e.w.QueryRow(`PRAGMA data_version`).Scan(&v1)
	if r := e.put(in[1], in[0]); r.Changed != 0 || !r.Until.Equal(tt0.Add(2*time.Hour)) {
		t.Fatalf("%+v", r)
	}
	if m := e.count(`SELECT count(*) FROM changes WHERE entity='tariff'`); m != 1 {
		t.Fatalf("a repeat wrote %d entries", m)
	}
	if v, _ := e.GetSetting(ctx, "tariff"); v != "1" {
		t.Fatal("not active")
	}
	// a changed value counts one rate
	in[1] = rin(tt0.Add(time.Hour), time.Hour, 0.41)
	if r := e.put(in...); r.Changed != 1 {
		t.Fatalf("%+v", r)
	}
	if m := e.count(`SELECT count(*) FROM changes WHERE entity='tariff'`); m != 2 {
		t.Fatal(m)
	}
}

func TestPutTrimsBothWays(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.put(rin(tt0, 2*time.Hour, 0.20))
	// a quarter in the middle of one stored span
	e.put(rin(tt0.Add(30*time.Minute), 15*time.Minute, 0.50))
	l, _ := e.Tariff(ctx, &tt0, nil)
	if len(l.Rates) != 3 || !l.Rates[0].End.Equal(tt0.Add(30*time.Minute)) || !l.Rates[2].Start.Equal(tt0.Add(45*time.Minute)) || !l.Rates[2].End.Equal(tt0.Add(2*time.Hour)) {
		t.Fatalf("%+v", l.Rates)
	}
	// an hour over three pieces replaces them all and trims the ends that stick out
	e.put(rin(tt0.Add(20*time.Minute), 80*time.Minute, 0.10))
	l, _ = e.Tariff(ctx, &tt0, nil)
	if len(l.Rates) != 3 || l.Rates[0].E4 != 2000 || !l.Rates[0].End.Equal(tt0.Add(20*time.Minute)) || l.Rates[1].E4 != 1000 || !l.Rates[1].End.Equal(tt0.Add(100*time.Minute)) || l.Rates[2].E4 != 2000 {
		t.Fatalf("%+v", l.Rates)
	}
	// hours over what was stored in quarters
	e.put(rin(tt0.Add(3*time.Hour), time.Hour, 0.3))
	e.put(rin(tt0.Add(3*time.Hour), 15*time.Minute, 0.31), rin(tt0.Add(3*time.Hour+15*time.Minute), 15*time.Minute, 0.32))
	e.put(rin(tt0.Add(3*time.Hour), time.Hour, 0.3))
	l, _ = e.Tariff(ctx, &tt0, nil)
	last := l.Rates[len(l.Rates)-1]
	if last.E4 != 3000 || !last.Start.Equal(tt0.Add(3*time.Hour)) || !last.End.Equal(tt0.Add(4*time.Hour)) {
		t.Fatalf("%+v", l.Rates)
	}
	// spans never overlap
	for i := 1; i < len(l.Rates); i++ {
		if l.Rates[i].Start.Before(l.Rates[i-1].End) {
			t.Fatalf("overlap %+v", l.Rates)
		}
	}
}

func TestPutMissingEndAndErrors(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	f := func(m int) RateIn { return RateIn{Start: tt0.Add(time.Duration(m) * time.Hour), Value: 0.2} }
	// Tibber style: no end, in any order; the last one lasts as long as the one before
	e.put(f(2), f(0), f(1))
	l, _ := e.Tariff(ctx, &tt0, nil)
	if len(l.Rates) != 3 || !l.Rates[0].End.Equal(tt0.Add(time.Hour)) || !l.Rates[2].End.Equal(tt0.Add(3*time.Hour)) {
		t.Fatalf("%+v", l.Rates)
	}
	bad := map[string][]RateIn{
		"missing end":   {f(0)},
		"nothing":       {},
		"before start":  {{Start: tt0, End: ptr(tt0.Add(-time.Hour)), Value: 0.2}},
		"too long":      {{Start: tt0, End: ptr(tt0.Add(32 * 24 * time.Hour)), Value: 0.2}},
		"overlap":       {rin(tt0, 2*time.Hour, 0.2), rin(tt0.Add(time.Hour), time.Hour, 0.3)},
		"too expensive": {rin(tt0, time.Hour, 1001)},
		"too cheap":     {rin(tt0, time.Hour, -10.5)},
	}
	for name, in := range bad {
		if msg := e.putErr(in...); msg == "" {
			t.Fatal(name)
		}
	}
	many := make([]RateIn, 1001)
	for i := range many {
		many[i] = rin(tt0.Add(time.Duration(i)*time.Hour), time.Hour, 0.1)
	}
	e.putErr(many...)
	if m := e.putErr(rin(tt0, 2*time.Hour, 0.2), rin(tt0.Add(time.Hour), time.Hour, 0.3)); !strings.Contains(m, "overlap") {
		t.Fatal(m)
	}
	// seconds are whole, the value is rounded to 1/10000
	e.put(RateIn{Start: tt0.Add(10*24*time.Hour + 500*time.Millisecond), End: ptr(tt0.Add(10*24*time.Hour + time.Hour + 900*time.Millisecond)), Value: 0.28415})
	l, _ = e.Tariff(ctx, ptr(tt0.Add(9*24*time.Hour)), nil)
	if len(l.Rates) != 1 || l.Rates[0].E4 != 2842 || l.Rates[0].Start.Nanosecond() != 0 {
		t.Fatalf("%+v", l.Rates)
	}
	// the error leaves everything as it was
	if n := e.count(`SELECT count(*) FROM tariff`); n != 4 {
		t.Fatal(n)
	}
}

func TestDeleteTariff(t *testing.T) {
	e := newEnv(t)
	p := e.person("Dee")
	e.card("T1", p)
	e.now = tt0.Add(30 * time.Minute)
	e.price("default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.put(rin(tt0, time.Hour, 0.20), rin(tt0.Add(time.Hour), time.Hour, 0.40))
	early := e.tcharge("T1", tt0, 0, time.Hour, 10000, nil)
	late := e.tcharge("T1", tt0.Add(time.Hour), 10000, time.Hour, 20000, nil)
	e.must(e.DeleteTariff(ctx, time.Time{}.Add(0)))
	_ = early
	// from before everything: all gone, sessions on the default price
	if x := e.session(early); x.PriceSource != "default" || *x.PriceE4 != 3000 {
		t.Fatalf("%+v", x)
	}
	if n := e.count(`SELECT count(*) FROM tariff`); n != 0 {
		t.Fatal(n)
	}
	e.put(rin(tt0, time.Hour, 0.20), rin(tt0.Add(time.Hour), time.Hour, 0.40))
	// from the middle of the first rate: it is cut, the earlier part stays
	cut := tt0.Add(30 * time.Minute)
	e.must(e.DeleteTariff(ctx, cut))
	l, _ := e.Tariff(ctx, &tt0, nil)
	if len(l.Rates) != 1 || !l.Rates[0].End.Equal(cut) || l.Active {
		t.Fatalf("%+v", l)
	}
	if v, ok := e.GetSetting(ctx, "tariff"); ok {
		t.Fatal("still active", v)
	}
	if x := e.session(late); x.PriceSource != "default" {
		t.Fatalf("%+v", x)
	}
	// the early session had its energy over the whole hour, half of it in the part that stays
	if x := e.session(early); x.PriceSource != "tariff" || *x.PriceE4 != (5000*2000+5000*3000)/10000 {
		t.Fatalf("%+v", x)
	}
	if n := e.count(`SELECT count(*) FROM changes WHERE entity='tariff' AND action='delete'`); n != 2 {
		t.Fatal(n)
	}
	// nothing to remove: no entry
	e.must(e.DeleteTariff(ctx, cut))
	if n := e.count(`SELECT count(*) FROM changes WHERE entity='tariff' AND action='delete'`); n != 2 {
		t.Fatal(n)
	}
}

func TestPreviewPriceUsesTariffPricing(t *testing.T) {
	e := newEnv(t)
	e.tariffEnv()
	e.put(rin(tt0, time.Hour, 0.20))
	e.tcharge("T1", tt0, 0, 2*time.Hour, 10000, nil)
	// half of the energy is outside the rates and costs the default price
	pv, err := e.PreviewPrice(ctx, "default", 0, i64(3000), tt0.Add(-time.Hour))
	e.must(err)
	if pv.Changed != 1 || pv.OldCents != 0 || pv.NewCents != 250 {
		t.Fatalf("%+v", pv)
	}
	e.price("default", 0, i64(3000), tt0.Add(-time.Hour))
	pv, _ = e.PreviewPrice(ctx, "default", 0, i64(3000), tt0.Add(-time.Hour))
	if pv.Changed != 0 {
		t.Fatalf("%+v", pv)
	}
}

func TestSplitTariffExact(t *testing.T) {
	rates := []Rate{{tt0, tt0.Add(time.Hour), 2000}, {tt0.Add(time.Hour), tt0.Add(2 * time.Hour), 4000}}
	s := tt0.Unix()
	// 7 Wh over 3 s cut after 1 s: floors of the cumulative values, nothing is lost
	r := []Rate{{time.Unix(s, 0), time.Unix(s+1, 0), 10}, {time.Unix(s+1, 0), time.Unix(s+3, 0), 20}}
	wh, cost := splitTariff([]cpoint{{s, 100}, {s + 3, 107}}, r)
	if wh != 7 || cost != 2*10+5*20 {
		t.Fatalf("%d %d", wh, cost)
	}
	// a jump at one instant costs the rate of that instant, also on the border
	wh, cost = splitTariff([]cpoint{{s + 3600, 0}, {s + 3600, 500}}, rates)
	if wh != 500 || cost != 500*4000 {
		t.Fatalf("%d %d", wh, cost)
	}
	// outside of every rate
	if wh, _ = splitTariff([]cpoint{{s + 9000, 0}, {s + 9100, 500}}, rates); wh != 0 {
		t.Fatal(wh)
	}
}

// Whatever the readings and the cuts: the parts add up to the session's energy, and one price everywhere gives the fixed price.
func TestSplitProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for n := 0; n < 3000; n++ {
		start := tt0.Add(time.Duration(rng.Intn(7200)) * time.Second)
		ms := int64(rng.Intn(1000))
		f := Facts{Start: start, MeterStart: &ms}
		dur := time.Duration(rng.Intn(6*3600)) * time.Second
		wh := ms
		for k, c := 0, rng.Intn(8); k < c; k++ {
			wh += int64(rng.Intn(4000)) - 300 // may fall
			f.Readings = append(f.Readings, Reading{At: start.Add(time.Duration(rng.Int63n(int64(dur)+1)) - time.Duration(rng.Intn(2))*time.Minute), Wh: max(0, wh), HasWh: true})
		}
		stop := ms + int64(rng.Intn(15000))
		f.Stops = []Stop{{At: start.Add(dur), Meter: &stop}}
		if rng.Intn(5) == 0 {
			f.Corr.MeterStop = i64(ms + int64(rng.Intn(15000)))
		}
		d := derive(f)
		curve := energyCurve(f, d)
		price := int64(rng.Intn(6000)) - 500
		var rates []Rate
		for at := tt0.Add(-time.Hour); at.Before(tt0.Add(12 * time.Hour)); {
			span := time.Duration(1+rng.Intn(7200)) * time.Second
			rates = append(rates, Rate{at, at.Add(span), price})
			at = at.Add(span)
		}
		tw, cost := splitTariff(curve, rates)
		if tw != d.Energy || cost != d.Energy*price {
			t.Fatalf("seed %d: energy %d split %d cost %d want %d", n, d.Energy, tw, cost, d.Energy*price)
		}
		if d.Energy > 0 && (curve[0].wh != *d.MeterStart || curve[len(curve)-1].wh != *d.MeterStart+d.Energy) {
			t.Fatalf("seed %d: curve %v", n, curve)
		}
		// random prices: never more than the energy, never outside the extreme prices
		for i := range rates {
			rates[i].E4 = int64(rng.Intn(6000))
		}
		if rng.Intn(3) == 0 {
			rates = rates[:len(rates)/2]
		}
		tw, cost = splitTariff(curve, rates)
		if tw > d.Energy || cost < 0 || cost > tw*6000 {
			t.Fatalf("seed %d: %d %d", n, tw, cost)
		}
	}
}

func TestRateRoundsHalfAwayFromZero(t *testing.T) {
	for v, want := range map[float64]int64{0.25075: 2508, -0.25075: -2508, 0.25074: 2507, -0.25074: -2507, 0.1: 1000, 0: 0, -0.00005: -1} {
		l, err := resolveRates([]RateIn{{Start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), End: ptr(time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)), Value: v}})
		if err != nil || l[0].E4 != want {
			t.Errorf("%v: %v %v, want %d", v, l, err, want)
		}
	}
}
