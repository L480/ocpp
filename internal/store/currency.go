package store

import (
	"context"
	"fmt"
	"strings"
)

// Currency is how amounts and prices look. The numbers are integer hundredths in all of them, so only currencies with
// 100 subunits are listed.
type Currency struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Money string `json:"money"` // # stands for the amount
	Unit  string `json:"unit"`  // of a price
}

// Currencies lists what can be chosen, the default first.
var Currencies = []Currency{
	{"EUR", "Euro", "# €", "ct/kWh"},
	{"CHF", "Swiss franc", "# CHF", "Rp./kWh"},
	{"USD", "US dollar", "$#", "¢/kWh"},
	{"GBP", "Pound sterling", "£#", "p/kWh"},
	{"AUD", "Australian dollar", "$#", "c/kWh"},
	{"CAD", "Canadian dollar", "$#", "¢/kWh"},
	{"CZK", "Czech koruna", "# Kč", "hal./kWh"},
	{"DKK", "Danish krone", "# kr.", "øre/kWh"},
	{"NZD", "New Zealand dollar", "$#", "c/kWh"},
	{"NOK", "Norwegian krone", "# kr", "øre/kWh"},
	{"PLN", "Polish zloty", "# zł", "gr/kWh"},
	{"SEK", "Swedish krona", "# kr", "öre/kWh"},
}

// Format writes integer hundredths as text: 6.33 €, -$0.05.
func (c Currency) Format(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return sign + strings.Replace(c.Money, "#", fmt.Sprintf("%d.%02d", cents/100, cents%100), 1)
}

func currencyByCode(code string) (Currency, bool) {
	for _, c := range Currencies {
		if c.Code == code {
			return c, true
		}
	}
	return Currencies[0], false
}

func currency(ctx context.Context, q dbq) Currency {
	var code string
	_ = q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='currency'`).Scan(&code)
	c, _ := currencyByCode(code)
	return c
}

func (s *Store) Currency(ctx context.Context) Currency { return currency(ctx, s.r) }

// SetCurrency changes how every amount is shown. Nothing is converted.
func (s *Store) SetCurrency(ctx context.Context, code string) (Currency, error) {
	c, ok := currencyByCode(code)
	if !ok {
		return Currency{}, Bad("Unknown currency")
	}
	return c, s.SetSettings(ctx, map[string]string{"currency": code}, "currency")
}
