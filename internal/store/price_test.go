package store

import (
	"testing"
	"time"
)

func TestPriceChangeInMiddleOfPeriod(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	before := e.charge("AB12", 0, 10000, time.Date(2026, 2, 20, 8, 0, 0, 0, time.UTC))
	_, err := e.AddPrice(ctx, "default", 0, i64(3500), time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), "New supplier")
	e.must(err)
	after := e.charge("AB12", 10000, 20000, time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC))
	if x := e.session(before); *x.PriceE4 != 2500 || *x.AmountCents != 250 {
		t.Fatalf("old price lost: %+v", x)
	}
	if x := e.session(after); *x.PriceE4 != 3500 || *x.AmountCents != 350 {
		t.Fatalf("new price: %+v", x)
	}
	h, _ := e.ListPrices(ctx, "default", 0)
	if len(h) != 2 || h[0].Label != "New supplier" || h[0].ValidTo != nil || h[1].ValidTo == nil || !h[1].ValidTo.Equal(h[0].ValidFrom) {
		t.Fatalf("history %+v", h)
	}
}

func TestRunningSessionAcrossValidFromUsesStartTime(t *testing.T) {
	e := newEnv(t)
	e.price("default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.price("default", 0, i64(3500), time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC))
	o := e.start("X", 0, time.Date(2026, 3, 10, 11, 30, 0, 0, time.UTC))
	e.stop(o.ID, 10000, time.Date(2026, 3, 10, 13, 0, 0, 0, time.UTC))
	if x := e.session(o.ID); *x.PriceE4 != 2500 {
		t.Fatalf("start time must decide: %d", *x.PriceE4)
	}
}

func TestBackdatedPriceTouchesOnlyUnbilledFromThatDate(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	e.price("default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	jan := e.charge("AB12", 0, 10000, time.Date(2026, 1, 10, 8, 0, 0, 0, time.UTC))
	feb := e.charge("AB12", 10000, 20000, time.Date(2026, 2, 10, 8, 0, 0, 0, time.UTC))
	_, err := e.CreateStatement(ctx, p, "2026-01-31", "") // bills January only
	e.must(err)
	mar := e.charge("AB12", 20000, 30000, time.Date(2026, 3, 5, 8, 0, 0, 0, time.UTC))
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pv, err := e.PreviewPrice(ctx, "default", 0, i64(3000), from)
	e.must(err)
	if pv.Changed != 2 || pv.OldCents != 500 || pv.NewCents != 600 || pv.BilledUnchange != 1 {
		t.Fatalf("%+v", pv)
	}
	if x := e.session(feb); *x.PriceE4 != 2500 {
		t.Fatal("dry run changed data")
	}
	e.price("default", 0, i64(3000), from)
	if x := e.session(jan); *x.PriceE4 != 2500 || !x.Billed {
		t.Fatalf("billed session changed: %+v", x)
	}
	if x := e.session(feb); *x.PriceE4 != 3000 {
		t.Fatalf("unbilled Feb: %+v", x)
	}
	if x := e.session(mar); *x.PriceE4 != 3000 {
		t.Fatalf("unbilled Mar: %+v", x)
	}
	// a price starting after the sessions changes none of them
	pv, _ = e.PreviewPrice(ctx, "default", 0, i64(9000), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	if pv.Changed != 0 {
		t.Fatalf("%+v", pv)
	}
}

func TestEditAndDeletePriceKeepBilledSessions(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("AB12", p)
	_, err := e.AddPrice(ctx, "default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "A")
	e.must(err)
	id := e.charge("AB12", 0, 10000, time.Date(2026, 2, 10, 8, 0, 0, 0, time.UTC))
	st, err := e.CreateStatement(ctx, p, "2026-02-28", "")
	e.must(err)
	prices, _ := e.ListPrices(ctx, "default", 0)
	e.must(e.UpdatePrice(ctx, prices[0].ID, PricePatch{PriceE4: Opt[int64]{true, i64(9999)}, Label: ptr("changed")}))
	if x := e.session(id); *x.PriceE4 != 2500 || *x.AmountCents != 250 {
		t.Fatalf("billed session followed an edited price: %+v", x)
	}
	e.must(e.DeletePrice(ctx, prices[0].ID))
	x := e.session(id)
	if *x.PriceE4 != 2500 || *x.AmountCents != 250 || !x.Billed {
		t.Fatalf("billed session followed a deleted price: %+v", x)
	}
	if s2, _ := e.GetStatement(ctx, st.ID); s2.TotalCents != 250 || s2.Items[0].PriceE4 != 2500 {
		t.Fatalf("%+v", s2)
	}
	// an unbilled session without any price shows "no price"
	id2 := e.charge("AB12", 10000, 20000, time.Date(2026, 3, 10, 8, 0, 0, 0, time.UTC))
	if e.session(id2).AmountCents != nil {
		t.Fatal("price after deletion")
	}
	if ch, _ := e.Changes(ctx, "price", "", 20); len(ch) < 3 {
		t.Fatalf("price changes not audited: %d", len(ch))
	}
}

func TestCardFilterByUIDAndPeriodBoundaries(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	q := e.person("Ben")
	c := e.card("AB12", p)
	e.card("12345", q) // all digits: a UID
	e.now = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	// Berlin is UTC+1 in January: 2026-01-01 00:00 local = 2025-12-31 23:00 UTC
	e.charge("AB12", 0, 1000, time.Date(2025, 12, 31, 22, 59, 0, 0, time.UTC)) // 23:59 local on 31 Dec: outside
	in1 := e.charge("AB12", 1000, 2000, time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC))
	in2 := e.charge("ab12", 2000, 3000, time.Date(2026, 3, 31, 21, 59, 0, 0, time.UTC)) // 23:59 CEST on 31 Mar: inside
	e.charge("AB12", 3000, 4000, time.Date(2026, 3, 31, 22, 0, 0, 0, time.UTC))         // 00:00 CEST on 1 Apr: outside
	e.charge("12345", 0, 500, time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC))
	from, _ := ParseWhen("2026-01-01", e.Loc, false)
	toEnd, _ := ParseWhen("2026-03-31", e.Loc, true)
	to := toEnd.Add(time.Second)
	e.price("default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	card, err := e.ResolveCard(ctx, "ab12")
	e.must(err)
	l, err := e.Sessions(ctx, SessionFilter{UID: card.UID, From: &from, To: &to, Limit: 1})
	e.must(err)
	if l.Totals.Count != 2 || len(l.Items) != 1 || l.Totals.EnergyWh != 2000 || l.Totals.AmountCents != 60 {
		t.Fatalf("%+v", l.Totals)
	}
	all, _ := e.All(ctx, SessionFilter{UID: card.UID, From: &from, To: &to})
	if all[0].ID != in2 || all[1].ID != in1 {
		t.Fatalf("order/ids %v", all)
	}
	// works after the card changed owner or was archived
	arch := true
	e.must(e.UpdateCard(ctx, c, CardPatch{PersonID: &q, Archived: &arch}))
	if l, _ = e.Sessions(ctx, SessionFilter{UID: "AB12", From: &from, To: &to}); l.Totals.Count != 2 {
		t.Fatalf("after archive: %d", l.Totals.Count)
	}
	// resolving
	if c, err := e.ResolveCard(ctx, "12345"); err != nil || c.UID != "12345" {
		t.Fatalf("digit UID: %+v %v", c, err)
	}
	if c, err := e.ResolveCard(ctx, "1"); err != nil || c.ID != 1 {
		t.Fatalf("digit id: %+v %v", c, err)
	}
	if _, err := e.ResolveCard(ctx, "NOPE"); err == nil {
		t.Fatal("unknown card resolved")
	}
	if _, err := e.ResolveCard(ctx, "999"); err == nil {
		t.Fatal("unknown id resolved")
	}
}
