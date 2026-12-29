package store

import (
	"strings"
	"testing"
)

func TestCurrencyFormat(t *testing.T) {
	for code, want := range map[string]string{"EUR": "6.33 €|-0.05 €", "CHF": "6.33 CHF|-0.05 CHF", "USD": "$6.33|-$0.05"} {
		c, ok := currencyByCode(code)
		if got := c.Format(633) + "|" + c.Format(-5); !ok || got != want {
			t.Errorf("%s: %s", code, got)
		}
	}
	amount := int64(633)
	for typ, want := range map[string]string{"session.completed": "($6.33)", "statement.created": ": $16.54."} {
		e := Event{Type: typ, Session: &EvSession{AmountCents: &amount}, Detail: map[string]any{"total": "16.54"}}
		if s := e.summarize("Garage", Currencies[2]); !strings.Contains(s, want) {
			t.Errorf("%s: %s", typ, s)
		}
	}
}
