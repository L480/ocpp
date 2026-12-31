package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// a statement of 10 kWh at 30 ct for Anna
func (e *curEnv) statement() store.Statement {
	e.t.Helper()
	p := int64(3000)
	if _, err := e.st.AddPrice(bg, "default", 0, &p, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), ""); err != nil {
		e.t.Fatal(err)
	}
	at := e.now.Add(-48 * time.Hour)
	o, err := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "04A1B2C3", MeterStart: 0, TS: at, HasTS: true})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: o.ID, MeterStop: 10000, TS: at.Add(time.Hour), HasTS: true}); err != nil {
		e.t.Fatal(err)
	}
	st, err := e.st.CreateStatement(bg, e.card.PersonID, "2026-05-31", "")
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func TestPaymentDetailsAreCheckedAndStored(t *testing.T) {
	e := newCurEnv(t)
	var p store.Payment
	if code := e.get("/api/v1/payment", &p); code != 200 || p != (store.Payment{}) {
		t.Fatalf("%d %+v", code, p)
	}
	for name, body := range map[string]string{
		"iban":      `{"name":"Anna","iban":"DE89370400440532013001"}`,
		"no iban":   `{"name":"Anna"}`,
		"no name":   `{"iban":"DE89370400440532013000"}`,
		"long name": `{"name":"` + strings.Repeat("a", 71) + `","iban":"DE89370400440532013000"}`,
		"bic":       `{"name":"Anna","iban":"DE89370400440532013000","bic":"COBADE"}`,
		"unknown":   `{"name":"Anna","iban":"DE89370400440532013000","x":1}`,
	} {
		code, b := e.do("PUT", "/api/v1/payment", body)
		if code != 400 {
			t.Errorf("%s: %d %s", name, code, b)
		}
		if strings.Contains(string(b), "3704") {
			t.Errorf("%s: the answer repeats the IBAN: %s", name, b)
		}
	}
	code, b := e.do("PUT", "/api/v1/payment", `{"name":" Anna Beispiel ","iban":"de89 3704 0044 0532 0130 00","bic":"cobadeffxxx"}`)
	if code != 200 || json.Unmarshal(b, &p) != nil || p != (store.Payment{Name: "Anna Beispiel", IBAN: "DE89370400440532013000", BIC: "COBADEFFXXX"}) {
		t.Fatalf("%d %s", code, b)
	}
	if e.get("/api/v1/payment", &p); p.IBAN != "DE89370400440532013000" {
		t.Fatalf("%+v", p)
	}
	// all empty removes it
	if code, b = e.do("PUT", "/api/v1/payment", `{"name":"","iban":"","bic":""}`); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	if e.get("/api/v1/payment", &p); p != (store.Payment{}) {
		t.Fatalf("%+v", p)
	}
}

func TestStatementPDFAndQR(t *testing.T) {
	e := newCurEnv(t)
	st := e.statement()
	get := func(path string) (*http.Response, []byte) {
		resp, err := http.Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp, buf.Bytes()
	}
	base := "/api/v1/statements/" + itoa(st.ID)
	resp, b := get(base + "/pdf")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/pdf" || resp.Header.Get("Content-Disposition") != `inline; filename="statement-`+st.Number+`.pdf"` || !bytes.HasPrefix(b, []byte("%PDF-")) {
		t.Fatalf("%d %v %q", resp.StatusCode, resp.Header, b[:min(len(b), 8)])
	}
	_, again := get(base + "/pdf")
	if !bytes.Equal(b, again) {
		t.Fatal("the same statement gave other bytes")
	}
	if resp, _ = get("/api/v1/statements/9999/pdf"); resp.StatusCode != 404 {
		t.Fatal(resp.StatusCode)
	}
	// no payment details, no code
	if resp, _ = get(base + "/payment-qr"); resp.StatusCode != 404 {
		t.Fatalf("%d", resp.StatusCode)
	}
	if code, b := e.do("PUT", "/api/v1/payment", `{"name":"Anna Beispiel","iban":"DE89370400440532013000"}`); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	resp, svg := get(base + "/payment-qr")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/svg+xml" || !bytes.HasPrefix(svg, []byte("<svg ")) {
		t.Fatalf("%d %v %q", resp.StatusCode, resp.Header, svg[:min(len(svg), 20)])
	}
	_, withQR := get(base + "/pdf")
	if bytes.Equal(withQR, b) {
		t.Fatal("the PDF does not change with payment details")
	}
	// paid: no code anywhere
	if code, body := e.do("POST", base+"/paid", nil); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if resp, _ = get(base + "/payment-qr"); resp.StatusCode != 404 {
		t.Fatalf("paid statement: %d", resp.StatusCode)
	}
	e.do("POST", base+"/unpaid", nil)
	if resp, _ = get(base + "/payment-qr"); resp.StatusCode != 200 {
		t.Fatalf("open again: %d", resp.StatusCode)
	}
	// another currency
	if _, err := e.st.SetCurrency(bg, "CHF"); err != nil {
		t.Fatal(err)
	}
	if resp, _ = get(base + "/payment-qr"); resp.StatusCode != 404 {
		t.Fatalf("CHF: %d", resp.StatusCode)
	}
	if _, err := e.st.SetCurrency(bg, "EUR"); err != nil {
		t.Fatal(err)
	}
	// cancelled
	if code, body := e.do("POST", base+"/cancel", nil); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if resp, _ = get(base + "/payment-qr"); resp.StatusCode != 404 {
		t.Fatalf("cancelled: %d", resp.StatusCode)
	}
	if resp, b = get(base + "/pdf"); resp.StatusCode != 200 || !bytes.HasPrefix(b, []byte("%PDF-")) {
		t.Fatalf("a cancelled statement still has a PDF: %d", resp.StatusCode)
	}
}

func TestEmailSettingsKeepThePDFSwitch(t *testing.T) {
	e := newCurEnv(t)
	var s struct {
		AttachPDF bool `json:"attach_pdf"`
	}
	if e.get("/api/v1/email/settings", &s); s.AttachPDF {
		t.Fatal("on by default")
	}
	if code, b := e.do("PUT", "/api/v1/email/settings", `{"attach_pdf":true}`); code != 200 || !strings.Contains(string(b), `"attach_pdf":true`) {
		t.Fatalf("%d %s", code, b)
	}
	// saving only the schedule leaves it as it is
	if code, b := e.do("PUT", "/api/v1/email/settings", `{"payment_qr":true}`); code != 200 || !strings.Contains(string(b), `"payment_qr":true`) || !strings.Contains(string(b), `"attach_pdf":true`) {
		t.Fatalf("%d %s", code, b)
	}
	if code, b := e.do("PUT", "/api/v1/email/settings", `{"bcc":[]}`); code != 200 || !strings.Contains(string(b), `"attach_pdf":true`) {
		t.Fatalf("%d %s", code, b)
	}
	if code, b := e.do("PUT", "/api/v1/email/settings", `{"attach_pdf":false}`); code != 200 || !strings.Contains(string(b), `"attach_pdf":false`) {
		t.Fatalf("%d %s", code, b)
	}
}
