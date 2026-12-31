package notify

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/smtptest"
	"github.com/L480/plugkeeper/internal/store"
)

// attachmentOf parses the last message and returns the text parts' type and the attached PDF, if any.
func (e *env) lastMessage() (top string, pdf []byte, name string) {
	e.t.Helper()
	l := e.smt.Messages()
	if len(l) == 0 {
		e.t.Fatal("no message")
	}
	m, err := mail.ReadMessage(strings.NewReader(l[len(l)-1].Data))
	if err != nil {
		e.t.Fatal(err)
	}
	mt, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if mt != "multipart/mixed" {
		return mt, nil, ""
	}
	r := multipart.NewReader(m.Body, params["boundary"])
	for {
		p, err := r.NextPart()
		if err != nil {
			return mt, pdf, name
		}
		if p.FileName() != "" {
			raw, _ := io.ReadAll(p)
			pdf, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(string(raw), "\r\n", ""))
			if err != nil {
				e.t.Fatal(err)
			}
			name = p.FileName()
		}
	}
}

func (e *env) attach(on bool) {
	e.t.Helper()
	if err := e.svc.SaveEmailSettings(bg, EmailPatch{AttachPDF: &on}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) openStatement() (store.Statement, int64) {
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	st, err := e.st.CreateStatement(bg, anna, "2026-11-30", "")
	if err != nil {
		e.t.Fatal(err)
	}
	return st, anna
}

func TestPDFIsAttachedOnlyWhenSwitchedOn(t *testing.T) {
	e := newEnv(t)
	st, _ := e.openStatement()
	if LoadEmailSettings(bg, e.st).AttachPDF {
		t.Fatal("on by default")
	}
	d, err := e.svc.EmailStatement(bg, st.ID)
	if err != nil || d.AttachPDF {
		t.Fatalf("%+v %v", d, err)
	}
	e.svc.Work()
	if top, pdf, _ := e.lastMessage(); top != "multipart/alternative" || pdf != nil {
		t.Fatalf("%s: the message changed without the switch", top)
	}
	e.attach(true)
	d, _ = e.svc.EmailStatement(bg, st.ID)
	if !d.AttachPDF {
		t.Fatal("not noted on the delivery")
	}
	e.svc.Work()
	top, pdf, name := e.lastMessage()
	if top != "multipart/mixed" || name != "statement-"+st.Number+".pdf" || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatalf("%s %q %q", top, name, pdf[:min(len(pdf), 10)])
	}
	// switching it off afterwards does not change what was queued, switching on does not change what was sent
	e.attach(false)
	if got, _ := e.st.GetDelivery(bg, d.ID); !got.AttachPDF || got.State != "sent" {
		t.Fatalf("%+v", got)
	}
}

func TestScheduledRunAttachesToo(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	e.attach(true)
	e.now = local(2026, 11, 30, 12, 0).UTC()
	e.schedule(1, "08:00")
	e.now = local(2026, 12, 1, 8, 1).UTC()
	e.svc.RunDue(bg)
	e.svc.Work()
	if top, pdf, _ := e.lastMessage(); top != "multipart/mixed" || pdf == nil {
		t.Fatal(top)
	}
}

func TestRetryOfAPaidStatementAsksForNoPayment(t *testing.T) {
	e := newEnv(t)
	st, _ := e.openStatement()
	without := e.svc.mustPDF(st)
	if _, err := e.st.SetPayment(bg, store.Payment{Name: "Anna Beispiel", IBAN: "DE89370400440532013000"}); err != nil {
		t.Fatal(err)
	}
	e.attach(true)
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "451 busy" } })
	d, _ := e.svc.EmailStatement(bg, st.ID)
	e.svc.Work()
	if got, _ := e.st.GetDelivery(bg, d.ID); got.State != "pending" {
		t.Fatalf("%+v", got)
	}
	if bytes.Equal(e.svc.mustPDF(st), without) {
		t.Fatal("no payment details on the open statement")
	}
	if err := e.st.SetPaid(bg, st.ID, true); err != nil {
		t.Fatal(err)
	}
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = nil })
	e.now = e.now.Add(time.Hour)
	e.svc.Work()
	if got, _ := e.st.GetDelivery(bg, d.ID); got.State != "sent" {
		t.Fatalf("%+v", got)
	}
	_, pdf, _ := e.lastMessage()
	if !bytes.Equal(pdf, without) {
		t.Fatal("the PDF of the paid statement has payment details or a status")
	}
}

func TestFailedPDFStopsTheEmail(t *testing.T) {
	e := newEnv(t)
	st, _ := e.openStatement()
	e.attach(true)
	d, _ := e.svc.EmailStatement(bg, st.ID)
	before := e.smt.DataCommands()
	// a delivery that names a statement that does not exist: no PDF, so no email
	res := e.svc.deliver(bg, store.Delivery{Type: "email", Purpose: "statement", Recipient: "anna@example.org", Subject: "s", Body: "<p>x</p>", AttachPDF: true, StatementID: ptr(int64(9999))})
	if res.Outcome != "failed" || !strings.Contains(res.Err, "The PDF could not be created") || e.smt.DataCommands() != before {
		t.Fatalf("%+v", res)
	}
	_ = d
}

func ptr[T any](v T) *T { return &v }

func TestTestEmailHasTheSamplePDF(t *testing.T) {
	e := newEnv(t)
	td, err := e.svc.SendTest(bg, "me@example.org", nil, nil)
	if err != nil || td.State != "sent" {
		t.Fatalf("%+v %v", td, err)
	}
	if top, pdf, _ := e.lastMessage(); top != "multipart/alternative" || pdf != nil {
		t.Fatal("PDF without the switch")
	}
	e.attach(true)
	td, err = e.svc.SendTest(bg, "me@example.org", nil, nil)
	if err != nil || td.State != "sent" || !td.AttachPDF {
		t.Fatalf("%+v %v", td, err)
	}
	if top, pdf, name := e.lastMessage(); top != "multipart/mixed" || name != "statement-2026-001.pdf" || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatalf("%s %s", top, name)
	}
}

func (s *Service) mustPDF(st store.Statement) []byte {
	b, err := s.StatementPDF(bg, st)
	if err != nil {
		panic(err)
	}
	return b
}

func TestPayBlockOnlyForAnOpenStatementInEuros(t *testing.T) {
	e := newEnv(t)
	st, _ := e.openStatement()
	if e.svc.PayBlock(bg, st) != nil {
		t.Fatal("a code without payment details")
	}
	if _, err := e.st.SetPayment(bg, store.Payment{Name: "Anna Beispiel", IBAN: "DE89370400440532013000"}); err != nil {
		t.Fatal(err)
	}
	b := e.svc.PayBlock(bg, st)
	if b == nil || b.Holder != "Anna Beispiel" || b.IBAN != "DE89 3704 0044 0532 0130 00" || b.Reference != "Statement "+st.Number || b.Amount != "3.00 €" || len(b.Matrix) < 21 {
		t.Fatalf("%+v", b)
	}
	for name, change := range map[string]func(*store.Statement){
		"paid":      func(s *store.Statement) { s.Status = "paid" },
		"cancelled": func(s *store.Statement) { s.Status = "cancelled" },
		"free":      func(s *store.Statement) { s.TotalCents = 0 },
		"negative":  func(s *store.Statement) { s.TotalCents = -5 },
		"too much":  func(s *store.Statement) { s.TotalCents = 100_000_000_000 },
	} {
		x := st
		change(&x)
		if e.svc.PayBlock(bg, x) != nil {
			t.Errorf("%s: a code", name)
		}
	}
	for cents, want := range map[int64]string{1: "0.01 €", 99_999_999_999: "999999999.99 €"} {
		x := st
		x.TotalCents = cents
		if b := e.svc.PayBlock(bg, x); b == nil || b.Amount != want {
			t.Errorf("%d: %+v", cents, b)
		}
	}
	if _, err := e.st.SetCurrency(bg, "CHF"); err != nil {
		t.Fatal(err)
	}
	if e.svc.PayBlock(bg, st) != nil {
		t.Fatal("a code in francs")
	}
}

func TestPDFNamesTheChargerThatMeasured(t *testing.T) {
	e := newEnv(t)
	if err := e.st.Boot(bg, "WB1", store.BootInfo{Vendor: "Vestel", Model: "EVC04", Serial: "OLD1"}); err != nil {
		t.Fatal(err)
	}
	st, _ := e.openStatement()
	was := st.Items[0].CPName
	renamed := "Old " + was
	if err := e.st.UpdateCP(bg, "WB1", store.CPPatch{Name: &renamed}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.CreateCP(bg, "WB9", was); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Boot(bg, "WB9", store.BootInfo{Vendor: "Vestel", Model: "EVC10", Serial: "NEW9"}); err != nil {
		t.Fatal(err)
	}
	st, err := e.st.GetStatement(bg, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	l, err := e.svc.chargersOf(bg, st)
	if err != nil || len(l) != 1 || l[0].Name != was || l[0].Serial != "OLD1" {
		t.Fatalf("%+v %v", l, err)
	}
}

func (e *env) paymentQR(on, details bool) {
	e.t.Helper()
	e.must(e.svc.SaveEmailSettings(bg, EmailPatch{PaymentQR: &on}))
	if details {
		_, err := e.st.SetPayment(bg, store.Payment{Name: "Anna & Ben Beispiel", IBAN: "DE89370400440532013000"})
		e.must(err)
	}
}

const qrImage = `<img src="data:image/png;base64,`

func TestPaymentQRInTheEmail(t *testing.T) {
	e := newEnv(t)
	st, _ := e.openStatement()
	send := func() store.Delivery {
		t.Helper()
		d, err := e.svc.EmailStatement(bg, st.ID)
		e.must(err)
		return d
	}
	if e.paymentQR(true, false); strings.Contains(send().Body, "Pay by bank transfer") {
		t.Fatal("a code without bank details")
	}
	if e.paymentQR(false, true); strings.Contains(send().Body, "Pay by bank transfer") {
		t.Fatal("a code although it is switched off")
	}
	e.paymentQR(true, false)
	d := send()
	for _, want := range []string{"Pay by bank transfer", "Anna &amp; Ben Beispiel", "DE89 3704 0044 0532 0130 00", "Statement " + st.Number, "3.00 €", qrImage} {
		if !strings.Contains(d.Body, want) {
			t.Errorf("no %s in the email", want)
		}
	}
	if d.AttachPDF {
		t.Error("the two switches depend on each other")
	}
	e.svc.Work()
	l := e.smt.Messages()
	if raw := l[len(l)-1].Data; !strings.Contains(raw, "multipart/related") || !strings.Contains(raw, "Content-ID: <image1.") && !strings.Contains(raw, "Content-Id: <image1.") || strings.Contains(raw, "multipart/mixed") {
		t.Fatalf("%.1500s", raw)
	}
	// a paid statement has nothing to pay
	e.must(e.st.SetPaid(bg, st.ID, true))
	if strings.Contains(send().Body, "Pay by bank transfer") {
		t.Fatal("a code on a paid statement")
	}
}

func TestPaymentQRInAnOwnText(t *testing.T) {
	e := newEnv(t)
	st, _ := e.openStatement()
	e.paymentQR(true, true)
	body := func(text string) string {
		t.Helper()
		e.must(e.svc.SaveTemplate(bg, "x", text))
		d, err := e.svc.EmailStatement(bg, st.ID)
		e.must(err)
		return d.Body
	}
	if b := body("<p>Thanks for your payment.</p>"); !strings.HasPrefix(b, "<p>Thanks for your payment.</p>") || strings.Count(b, qrImage) != 1 {
		t.Fatalf("not below a text without it: %.300s", b)
	}
	if b := body(`{% if payment %}<img src="{{ payment.qr }}">{% endif %}<p>End</p>`); strings.Count(b, qrImage) != 1 || !strings.HasSuffix(b, "<p>End</p>") || strings.Contains(b, "Pay by bank transfer") {
		t.Fatalf("not where the text wants it: %.300s", b)
	}
	if err := e.svc.SaveTemplate(bg, "x", "{{ payment.holder }}"); err == nil {
		t.Fatal("saved a text that fails without a code")
	}
	if err := e.svc.SaveTemplate(bg, "x", "{% if payment %}{{ payment.name }}{% endif %}"); err == nil {
		t.Fatal("saved a text that fails with a code")
	}
}

func TestPaymentQRInScheduledAndTestEmailsAndThePreview(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	e.paymentQR(true, true)
	e.must(e.svc.runMonth(bg, local(2026, 12, 1, 8, 0), e.svc.emailSettings(bg)))
	l, err := e.st.ListDeliveries(bg, store.DeliveryFilter{})
	if err != nil || len(l) != 1 {
		t.Fatalf("%d %v", len(l), err)
	}
	if d, _ := e.st.GetDelivery(bg, l[0].ID); d.Trigger != "scheduled" || !strings.Contains(d.Body, qrImage) {
		t.Fatalf("%s: no code", d.Trigger)
	}
	if d, err := e.svc.SendTest(bg, "anna@example.org", nil, nil); err != nil || !strings.Contains(d.Body, qrImage) {
		t.Fatal("no code in the test email", err)
	}
	p := e.svc.PreviewTemplate(bg, "statement", "", "", 0, "")
	if h, _ := e.svc.PreviewHTML(p.Token); !strings.Contains(h, qrImage) || !strings.Contains(p.Text, "DE89 3704 0044 0532 0130 00") {
		t.Fatalf("no code in the preview: %s", p.Text)
	}
}

func TestStatementsForTheRecordAskForNoPayment(t *testing.T) {
	e := newEnv(t)
	st, anna := e.openStatement()
	if _, err := e.st.SetPayment(bg, store.Payment{Name: "Anna Beispiel", IBAN: "DE89370400440532013000"}); err != nil {
		t.Fatal(err)
	}
	on := true
	if err := e.svc.SaveEmailSettings(bg, EmailPatch{AttachPDF: &on, PaymentQR: &on}); err != nil {
		t.Fatal(err)
	}
	send := func() store.Delivery {
		t.Helper()
		d, err := e.svc.EmailStatement(bg, st.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := send(); !strings.Contains(d.Body, "DE89 3704") || !strings.Contains(d.Body, "The amount due is") {
		t.Fatal("no bank details without the setting")
	}
	bill, _ := e.st.GetStatement(bg, st.ID)
	withPay, err := e.svc.StatementPDF(bg, bill)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdatePerson(bg, anna, store.PersonPatch{RecordOnly: &on}); err != nil {
		t.Fatal(err)
	}
	record, _ := e.st.GetStatement(bg, st.ID)
	if !record.RecordOnly || e.svc.PayBlock(bg, record) != nil {
		t.Fatalf("%+v", record)
	}
	b, err := e.svc.StatementPDF(bg, record)
	if err != nil || len(b) >= len(withPay) {
		t.Fatalf("%v, %d and %d bytes", err, len(b), len(withPay))
	}
	if d := send(); strings.Contains(d.Body, "DE89 3704") || strings.Contains(d.Body, "amount due") || !strings.Contains(d.Body, "The total is") {
		t.Fatal(d.Body)
	}
	// the PDF looks the same whether it is paid or not
	if err := e.st.SetPaid(bg, st.ID, true); err != nil {
		t.Fatal(err)
	}
	paid, _ := e.st.GetStatement(bg, st.ID)
	if p, err := e.svc.StatementPDF(bg, paid); err != nil || !bytes.Equal(p, b) {
		t.Fatalf("%v, the payment status is in the PDF", err)
	}
	if d := send(); strings.Contains(d.Body, "already paid") {
		t.Fatal(d.Body)
	}
}

func TestScheduledRunKnowsTheRecordSetting(t *testing.T) {
	e := newEnv(t)
	e.price()
	on := true
	if _, err := e.st.SetPayment(bg, store.Payment{Name: "Anna Beispiel", IBAN: "DE89370400440532013000"}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SaveEmailSettings(bg, EmailPatch{PaymentQR: &on}); err != nil {
		t.Fatal(err)
	}
	anna, ben := e.person("Anna", "anna@example.org", true), e.person("Ben", "ben@example.org", true)
	if err := e.st.UpdatePerson(bg, anna, store.PersonPatch{RecordOnly: &on}); err != nil {
		t.Fatal(err)
	}
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	e.charge(ben, local(2026, 11, 6, 18, 0), 10000)
	if err := e.svc.runMonth(bg, local(2026, 12, 1, 8, 0), e.svc.emailSettings(bg)); err != nil {
		t.Fatal(err)
	}
	l, err := e.st.ListDeliveries(bg, store.DeliveryFilter{})
	if err != nil || len(l) != 2 {
		t.Fatalf("%v %d", err, len(l))
	}
	for _, d := range l {
		full, _ := e.st.GetDelivery(bg, d.ID)
		if has := strings.Contains(full.Body, "DE89 3704"); has != (*full.PersonID == ben) {
			t.Errorf("%s: bank details %v", full.Recipient, has)
		}
	}
}
