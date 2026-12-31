package notify

import (
	"context"
	"fmt"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/payment"
	"github.com/L480/plugkeeper/internal/pdf"
	"github.com/L480/plugkeeper/internal/store"
)

// PayBlock is what the transfer of an open statement needs, or nil: only an open statement in euros with an amount the
// transfer can carry, and saved payment details, get a code.
func (s *Service) PayBlock(ctx context.Context, st store.Statement) *pdf.Pay {
	pay := s.St.Payment(ctx)
	if !pay.Set() || st.Status != "open" || s.St.Currency(ctx).Code != "EUR" || st.TotalCents < 1 || st.TotalCents > payment.MaxCents {
		return nil
	}
	ref := "Statement " + st.Number
	m, err := payment.Matrix(payment.EPC(pay.Name, pay.IBAN, pay.BIC, st.TotalCents, ref))
	if err != nil {
		return nil
	}
	return &pdf.Pay{Holder: pay.Name, IBAN: payment.FormatIBAN(pay.IBAN), Reference: ref, Amount: store.Currencies[0].Format(st.TotalCents), Matrix: m}
}

// StatementPDF renders a statement as it is now.
func (s *Service) StatementPDF(ctx context.Context, st store.Statement) ([]byte, error) {
	cps, err := s.St.ListCPs(ctx)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, it := range st.Items {
		used[it.CPName] = true
	}
	var chargers []pdf.Charger
	for _, c := range cps {
		if used[c.Name] {
			chargers = append(chargers, pdf.Charger{Name: c.Name, Vendor: c.Vendor, Model: c.Model, Serial: c.Serial})
		}
	}
	b, err := pdf.Render(pdf.Input{Statement: st, Currency: s.St.Currency(ctx), Loc: s.St.Loc, Chargers: chargers, Pay: s.PayBlock(ctx, st)})
	if err != nil {
		return nil, fmt.Errorf("the PDF could not be created: %w", err)
	}
	return b, nil
}

// PDFName is the file name of a statement's PDF.
func PDFName(st store.Statement) string { return "statement-" + st.Number + ".pdf" }

// pdfOf makes the PDF of what a delivery is about, as it is now: a paid statement is sent as paid. The test email has the sample.
func (s *Service) pdfOf(ctx context.Context, d store.Delivery) ([]byte, string, error) {
	if d.StatementID == nil {
		st, _ := email.SampleStatement(s.St.Loc)
		b, err := pdf.Render(pdf.Input{Statement: st, Currency: s.St.Currency(ctx), Loc: s.St.Loc, Chargers: []pdf.Charger{{Name: "Garage"}}})
		return b, PDFName(st), err
	}
	st, err := s.St.GetStatement(ctx, *d.StatementID)
	if err != nil {
		return nil, "", err
	}
	b, err := s.StatementPDF(ctx, st)
	return b, PDFName(st), err
}
