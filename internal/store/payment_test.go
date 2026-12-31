package store

import (
	"strings"
	"testing"
)

func TestPaymentRoundTripAndLog(t *testing.T) {
	e := newEnv(t)
	if e.Payment(ctx).Set() {
		t.Fatal("set on a new database")
	}
	got, err := e.SetPayment(ctx, Payment{Name: "Anna Beispiel", IBAN: "DE89 3704 0044 0532 0130 00", BIC: " cobadeffxxx"})
	e.must(err)
	if got != (Payment{"Anna Beispiel", "DE89370400440532013000", "COBADEFFXXX"}) || e.Payment(ctx) != got {
		t.Fatalf("%+v %+v", got, e.Payment(ctx))
	}
	// the change is logged, the number is not
	var logged string
	e.must(e.r.QueryRow(`SELECT group_concat(detail) FROM changes WHERE entity='settings'`).Scan(&logged))
	if !strings.Contains(logged, "payment.iban") || strings.Contains(logged, "3704") {
		t.Fatalf("%q", logged)
	}
	if _, err := e.SetPayment(ctx, Payment{Name: "Anna", IBAN: "DE00"}); err == nil || strings.Contains(err.Error(), "DE00") {
		t.Fatal(err)
	}
	if e.Payment(ctx).IBAN != "DE89370400440532013000" {
		t.Fatal("a refused change was stored")
	}
	if _, err := e.SetPayment(ctx, Payment{}); err != nil || e.Payment(ctx).Set() {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM settings WHERE key LIKE 'payment.%'`) != 0 {
		t.Fatal("keys stay")
	}
}
