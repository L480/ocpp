package notify

import (
	"context"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/payment"
	"github.com/L480/plugkeeper/internal/pdf"
	"github.com/L480/plugkeeper/internal/store"
)

// PayBlock is what the transfer of an open statement needs, or nil: only an open statement in euros with an amount the
// transfer can carry, and saved payment details, get a code, and none that is for the record only.
func (s *Service) PayBlock(ctx context.Context, st store.Statement) *pdf.Pay {
	pay := s.St.Payment(ctx)
	if !pay.Set() || st.RecordOnly || st.Status != "open" || s.St.Currency(ctx).Code != "EUR" || st.TotalCents < 1 || st.TotalCents > payment.MaxCents {
		return nil
	}
	ref := "Statement " + st.Number
	m, err := payment.Matrix(payment.EPC(pay.Name, pay.IBAN, pay.BIC, st.TotalCents, ref))
	if err != nil {
		return nil
	}
	return &pdf.Pay{Holder: pay.Name, IBAN: payment.FormatIBAN(pay.IBAN), Reference: ref, Amount: store.Currencies[0].Format(st.TotalCents), Matrix: m}
}

// chargersOf lists the chargers of a statement's sessions, each with the name the statement has for it, even if it was renamed since.
func (s *Service) chargersOf(ctx context.Context, st store.Statement) ([]pdf.Charger, error) {
	cps, err := s.St.ListCPs(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]store.ChargePoint{}
	for _, c := range cps {
		byID[c.ID] = c
	}
	seen := map[[2]string]bool{}
	var chargers []pdf.Charger
	for _, it := range st.Items {
		k := [2]string{it.CPID, it.CPName}
		if c, ok := byID[it.CPID]; ok && !seen[k] {
			seen[k] = true
			chargers = append(chargers, pdf.Charger{Name: it.CPName, Vendor: c.Vendor, Model: c.Model, Serial: c.Serial})
		}
	}
	return chargers, nil
}

// StatementPDF renders a statement as it is now.
func (s *Service) StatementPDF(ctx context.Context, st store.Statement) ([]byte, error) {
	chargers, err := s.chargersOf(ctx, st)
	if err != nil {
		return nil, err
	}
	b, err := pdf.Render(pdf.Input{Statement: st, Currency: s.St.Currency(ctx), Loc: s.St.Loc, Chargers: chargers, Pay: s.PayBlock(ctx, st)})
	if err != nil {
		return nil, err
	}
	return b, nil
}

// PDFName is the file name of a statement's PDF.
func PDFName(st store.Statement) string { return "statement-" + st.Number + ".pdf" }

// pdfOf makes the PDF of what a delivery is about, as it is now: once a statement is paid, it has no payment details. The test email has the sample.
func (s *Service) pdfOf(ctx context.Context, d store.Delivery) ([]byte, string, error) {
	if d.StatementID == nil {
		st, _ := email.SampleStatement(s.St.Loc)
		b, err := pdf.Render(pdf.Input{Statement: st, Currency: s.St.Currency(ctx), Loc: s.St.Loc, Chargers: []pdf.Charger{{Name: "Garage"}}, Pay: s.PayBlock(ctx, st)})
		return b, PDFName(st), err
	}
	st, err := s.St.GetStatement(ctx, *d.StatementID)
	if err != nil {
		return nil, "", err
	}
	b, err := s.StatementPDF(ctx, st)
	return b, PDFName(st), err
}
