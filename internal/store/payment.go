package store

import (
	"context"

	"github.com/L480/plugkeeper/internal/payment"
)

// Payment is where statements are paid to; all three empty means nothing is set.
type Payment struct {
	Name string `json:"name"`
	IBAN string `json:"iban"` // without spaces
	BIC  string `json:"bic"`
}

func (p Payment) Set() bool { return p.IBAN != "" }

func (s *Store) Payment(ctx context.Context) Payment {
	var p Payment
	p.Name, _ = s.GetSetting(ctx, "payment.name")
	p.IBAN, _ = s.GetSetting(ctx, "payment.iban")
	p.BIC, _ = s.GetSetting(ctx, "payment.bic")
	if p.Name == "" || p.IBAN == "" {
		return Payment{}
	}
	return p
}

// SetPayment checks and stores the details; empty ones remove them.
func (s *Store) SetPayment(ctx context.Context, in Payment) (Payment, error) {
	if in.Name == "" && in.IBAN == "" && in.BIC == "" {
		return Payment{}, s.DeleteSettings(ctx, "payment", "payment.name", "payment.iban", "payment.bic")
	}
	name, err := payment.CheckName(in.Name)
	if err != nil {
		return Payment{}, Bad("%v", err)
	}
	iban, err := payment.NormalizeIBAN(in.IBAN)
	if err != nil {
		return Payment{}, Bad("%v", err)
	}
	bic, err := payment.NormalizeBIC(in.BIC)
	if err != nil {
		return Payment{}, Bad("%v", err)
	}
	out := Payment{Name: name, IBAN: iban, BIC: bic}
	return out, s.SetSettings(ctx, map[string]string{"payment.name": name, "payment.iban": iban, "payment.bic": bic}, "payment")
}
