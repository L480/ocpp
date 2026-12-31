package store

import (
	"testing"
	"time"
)

func (e *env) cardOf(uid string) Card {
	c, err := e.ResolveCard(ctx, uid)
	e.must(err)
	return c
}

func (e *env) costItem(c StopCosts, wh int64) (int64, bool) {
	for _, i := range c.Items {
		if i.EnergyWh == wh {
			return i.AmountCents, true
		}
	}
	return 0, false
}

func TestCostsFixedPriceIsExact(t *testing.T) {
	e := newEnv(t)
	e.card("T1", e.person("Cleo"))
	c := e.cardOf("T1")
	if r, _ := e.StartCosts(ctx, c, Rule{}); len(r.Items) != 0 || r.Approx {
		t.Fatalf("no price: %+v", r)
	}
	e.price("default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	r, err := e.StartCosts(ctx, c, Rule{})
	e.must(err)
	if r.Approx || len(r.Items) != 20 || r.Items[0] != (CostItem{5000, 125}) || r.Items[19] != (CostItem{100000, 2500}) {
		t.Fatalf("%+v", r)
	}
	// a price of the card wins; with a tariff in the future it is still exact
	e.price("card", c.ID, i64(1000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.put(rin(e.now, 24*time.Hour, 0.99))
	if r, _ = e.StartCosts(ctx, c, Rule{}); r.Approx || r.Items[0].AmountCents != 50 {
		t.Fatalf("%+v", r)
	}
}

func TestCostsTwoRatesAndNightSchedule(t *testing.T) {
	e := newEnv(t)
	e.card("T1", e.person("Cleo"))
	c := e.cardOf("T1")
	e.price("default", 0, i64(5000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.now = time.Date(2026, 3, 10, 17, 0, 0, 0, time.UTC) // 18:00 local
	day := time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)
	// day 0.40, night 0.10 (22:00 to 06:00 local is 21:00 to 05:00 UTC), for today only
	e.put(rin(day, 21*time.Hour, 0.40), rin(day.Add(21*time.Hour), 8*time.Hour, 0.10), rin(day.Add(29*time.Hour), 4*time.Hour, 0.40))
	rule := Rule{Schedule: &Schedule{From: "22:00", To: "06:00"}}
	r, err := e.StartCosts(ctx, c, rule)
	e.must(err)
	// nothing before 22:00, then 11.04 kW: 5 kWh and 45 kWh at the night rate
	if a, ok := e.costItem(r, 5000); !ok || a != 50 || !r.Approx {
		t.Fatalf("%+v", r)
	}
	if a, _ := e.costItem(r, 45000); a != 450 {
		t.Fatalf("%+v", r)
	}
	// skipping the schedule starts at once at the day rate
	rule.IgnoreSchedule = true
	if r, _ = e.StartCosts(ctx, c, rule); r.Items[0].AmountCents != 200 {
		t.Fatalf("%+v", r)
	}
}

func TestCostsRunningSessionIncludesWhatIsCharged(t *testing.T) {
	e := newEnv(t)
	e.card("T1", e.person("Cleo"))
	e.price("default", 0, i64(5000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.now = tt0
	e.put(rin(tt0, 6*time.Hour, 0.20))
	o := e.start("T1", 0, tt0)
	e.now = tt0.Add(20 * time.Minute)
	e.must(e.AddMeterValuesQuick(o.ID, 3000, e.now))
	e.must(e.SaveStopAfter(ctx, o.ID, i64(12345)))
	x, ok := e.RunningSession(ctx, "CP1", 1)
	if !ok {
		t.Fatal("not running")
	}
	r, err := e.RunningCosts(ctx, x, Rule{})
	e.must(err)
	if r == nil || !r.Approx {
		t.Fatalf("%+v", r)
	}
	// 3 kWh are paid already, everything at 0.20: the whole session of 5 kWh costs 1.00
	if a, _ := e.costItem(*r, 5000); a != 100 {
		t.Fatalf("%+v", r)
	}
	if a, ok := e.costItem(*r, 12345); !ok || a != 247 { // 2.469 rounded
		t.Fatalf("own stop-after missing: %+v", r)
	}
	if _, ok := e.costItem(*r, 3000); ok {
		t.Fatal("below what is charged")
	}
	// a pause chosen by hand would never end: the forecast goes on as if it resumed
	p0 := int64(0)
	if r2, _ := e.RunningCosts(ctx, x, Rule{Chosen: &p0}); r2 == nil || len(r2.Items) != len(r.Items) {
		t.Fatalf("%+v", r2)
	}
}

func TestCostsNextDayFallsBackToTheDayBefore(t *testing.T) {
	e := newEnv(t)
	e.card("T1", e.person("Cleo"))
	c := e.cardOf("T1")
	e.now = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	// rates only until 13:00 today, but a whole day before: yesterday's prices stand in
	e.put(rin(e.now.Add(-24*time.Hour), 25*time.Hour, 0.10))
	e.put(rin(e.now.Add(-24*time.Hour+time.Hour), time.Hour, 0.30))
	// rates are known for yesterday 12:00 to today 13:00; 11 kW for 5 kWh takes 27 minutes: still inside
	r, _ := e.StartCosts(ctx, c, Rule{})
	if a, _ := e.costItem(r, 5000); a != 50 || !r.Approx {
		t.Fatalf("%+v", r)
	}
	// 100 kWh need 9 hours: after 13:00 the rate of the day before (yesterday 13:00 to 14:00 is 0.30) is used
	if a, ok := e.costItem(r, 100000); !ok || a <= 1000 {
		t.Fatalf("%+v", r)
	}
}

// after the dynamic prices were removed, yesterday's rates do not price what is still to come
func TestCostsRunningSessionWithoutRatesAheadUsesTheDefaultPrice(t *testing.T) {
	e := newEnv(t)
	e.card("T1", e.person("Cleo"))
	e.price("default", 0, i64(5000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.now = tt0
	e.put(rin(tt0.Add(-3*time.Hour), 25*time.Hour, 0.20))
	o := e.start("T1", 0, tt0)
	e.now = tt0.Add(20 * time.Minute)
	e.must(e.AddMeterValuesQuick(o.ID, 3000, e.now))
	e.now = tt0.Add(23 * time.Hour)
	x, ok := e.RunningSession(ctx, "CP1", 1)
	if !ok {
		t.Fatal("not running")
	}
	r, err := e.RunningCosts(ctx, x, Rule{})
	e.must(err)
	// 3 kWh at 0.20 are charged, the 2 kWh to come cost 0.50 each
	if r == nil || r.Approx {
		t.Fatalf("%+v", r)
	}
	if a, _ := e.costItem(*r, 5000); a != 160 {
		t.Fatalf("%+v", r)
	}
}

func TestCostsStopWhereNoPriceIsKnown(t *testing.T) {
	e := newEnv(t)
	e.card("T1", e.person("Cleo"))
	c := e.cardOf("T1")
	e.now = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	e.put(rin(e.now, time.Hour, 0.10)) // no default price, nothing yesterday
	r, _ := e.StartCosts(ctx, c, Rule{})
	// one hour at 11.04 kW holds 11 kWh
	if len(r.Items) != 2 || r.Items[1].EnergyWh != 10000 || r.Items[1].AmountCents != 100 {
		t.Fatalf("%+v", r)
	}
	e.price("default", 0, i64(5000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	if r, _ = e.StartCosts(ctx, c, Rule{}); len(r.Items) != 20 {
		t.Fatalf("%+v", r)
	}
}

func TestCostsPowerIsTheCardsUsualPowerAndCapped(t *testing.T) {
	e := newEnv(t)
	e.card("T1", e.person("Cleo"))
	c := e.cardOf("T1")
	e.price("default", 0, i64(5000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.now = tt0
	e.put(rin(tt0, 24*time.Hour, 0.20))
	// last charge: 2 kWh in two readings at 6 kW, then a trickle that does not count
	o := e.start("T1", 0, tt0.Add(-5*time.Hour))
	for i, p := range []int64{6000, 6000, 100} {
		pw := p
		_, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: o.ID, HasTx: true, Samples: []Sample{{TS: tt0.Add(-4*time.Hour + time.Duration(i)*time.Minute), HasTS: true, EnergyWh: i64(int64(i+1) * 1000), PowerW: &pw}}})
		e.must(err)
	}
	e.stop(o.ID, 3000, tt0.Add(-3*time.Hour))
	if w := e.usualPower(ctx, "t1"); w != 6000 {
		t.Fatal(w)
	}
	r, _ := e.StartCosts(ctx, c, Rule{})
	// 5 kWh at 6 kW take 50 minutes, all at 0.20; the price per kWh does not depend on power, so the next check is the cap
	if a, _ := e.costItem(r, 5000); a != 100 {
		t.Fatalf("%+v", r)
	}
	// 6 A caps the power at 4.14 kW: the 100 kWh take 24 h, the rates know only 24 h from now
	six := int64(6)
	r, _ = e.StartCosts(ctx, c, Rule{Chosen: &six})
	if _, ok := e.costItem(r, 95000); !ok {
		t.Fatalf("%+v", r)
	}
}

// the charge waits for the one night of the week the card may charge in
func TestCostsWaitForTheDayOfTheSchedule(t *testing.T) {
	e := newEnv(t)
	e.card("T1", e.person("Cleo"))
	c := e.cardOf("T1")
	e.price("default", 0, i64(5000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.now = time.Date(2026, 3, 10, 17, 0, 0, 0, time.UTC) // Tuesday 18:00 local
	thu := time.Date(2026, 3, 12, 0, 0, 0, 0, time.UTC)
	e.put(rin(thu.Add(21*time.Hour), 8*time.Hour, 0.10)) // Thursday 22:00 to Friday 06:00 local
	rule := Rule{Schedule: &Schedule{From: "22:00", To: "06:00", Days: []string{"thu"}}}
	r, err := e.StartCosts(ctx, c, rule)
	e.must(err)
	if a, ok := e.costItem(r, 5000); !ok || a != 50 {
		t.Fatalf("%+v", r)
	}
}
