package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/smtptest"
	"github.com/L480/plugkeeper/internal/store"
)

// R3: an email that waits for its retry says what is true when it goes out, not what was true when it was queued
func TestQueuedStatementEmailShowsPaymentNow(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	st, err := e.st.CreateStatement(bg, anna, "2026-11-30", "")
	e.must(err)
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "451 busy" } })
	d, err := e.svc.EmailStatement(bg, st.ID)
	e.must(err)
	e.svc.Work()
	if d, _ = e.st.GetDelivery(bg, d.ID); d.State != "pending" || !strings.Contains(d.Body, "amount due") {
		t.Fatalf("%+v", d)
	}
	e.must(e.st.SetPaid(bg, st.ID, true)) // the payment arrived another way
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = nil })
	e.now = e.now.Add(time.Hour)
	e.svc.Work()
	d, _ = e.st.GetDelivery(bg, d.ID)
	if d.State != "sent" || strings.Contains(d.Body, "amount due") || !strings.Contains(d.Body, "already paid") {
		t.Fatalf("the email asks for money that was paid: %s\n%s", d.State, d.Body)
	}
	// the same way back, and for a failed email that is retried by hand
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "554 no" } })
	d2, err := e.svc.EmailStatement(bg, st.ID)
	e.must(err)
	e.svc.Work()
	if d2, _ = e.st.GetDelivery(bg, d2.ID); d2.State != "failed" || !strings.Contains(d2.Body, "already paid") {
		t.Fatalf("%+v", d2)
	}
	e.must(e.st.SetPaid(bg, st.ID, false))
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = nil })
	e.must(e.svc.RetryDelivery(bg, d2.ID))
	e.svc.Work()
	if d2, _ = e.st.GetDelivery(bg, d2.ID); d2.State != "sent" || !strings.Contains(d2.Body, "amount due") {
		t.Fatalf("%s\n%s", d2.State, d2.Body)
	}
}

// R3: a delivery that is being sent while the statement is marked paid may go out, but its retry renders again
func TestPaidWhileSendingRendersAgainOnRetry(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	st, err := e.st.CreateStatement(bg, anna, "2026-11-30", "")
	e.must(err)
	d, err := e.svc.EmailStatement(bg, st.ID)
	e.must(err)
	c, err := e.st.Claim(bg, d.ID) // in flight with the old text
	e.must(err)
	if c == nil || !strings.Contains(c.Body, "amount due") {
		t.Fatalf("%+v", c)
	}
	e.must(e.st.SetPaid(bg, st.ID, true))
	e.must(e.st.Finish(bg, d.ID, store.Result{Outcome: "retry", Err: "busy", Retry: e.now}))
	got, _ := e.st.GetDelivery(bg, d.ID)
	if got.State != "pending" || got.Body != "" {
		t.Fatalf("the old text is still queued: %+v", got)
	}
	e.svc.Work()
	if got, _ = e.st.GetDelivery(bg, d.ID); got.State != "sent" || !strings.Contains(got.Body, "already paid") {
		t.Fatalf("%s %s", got.State, got.Body)
	}
	// a delivery that went out as it was keeps its text
	d3, err := e.svc.EmailStatement(bg, st.ID)
	e.must(err)
	c, _ = e.st.Claim(bg, d3.ID)
	e.must(e.st.SetPaid(bg, st.ID, false))
	e.must(e.st.Finish(bg, d3.ID, store.Result{Outcome: "sent"}))
	if got, _ = e.st.GetDelivery(bg, d3.ID); got.State != "sent" || got.Body == "" {
		t.Fatalf("%+v", got)
	}
}

// R10: a field that is explicitly empty is the default, as in the preview; one that is absent is the saved text
func TestTestEmailTreatsEmptyFieldLikeThePreview(t *testing.T) {
	e := newEnv(t)
	custom := "Custom subject"
	e.must(e.svc.SaveTemplate(bg, custom, "<p>custom body</p>"))
	empty := ""
	d, err := e.svc.SendTest(bg, "me@example.org", &empty, nil)
	e.must(err)
	if !strings.HasPrefix(d.Subject, "[Test] Your charging statement for") || !strings.Contains(d.Body, "custom body") {
		t.Fatalf("%q %q", d.Subject, d.Body)
	}
	d, err = e.svc.SendTest(bg, "me@example.org", nil, &empty)
	e.must(err)
	if d.Subject != "[Test] Custom subject" || strings.Contains(d.Body, "custom body") {
		t.Fatalf("%q %q", d.Subject, d.Body)
	}
}
