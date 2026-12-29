package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/smtptest"
	"github.com/L480/plugkeeper/internal/store"
)

// Cancelling a statement takes its email out of the queue, also while SMTP was failing.
func TestCancelledStatementIsNotEmailedAfterSMTPRecovers(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", false)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "451 try later" } })
	st, err := e.st.CreateStatement(bg, anna, "2026-11-30", "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.EmailStatement(bg, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Work() // fails, stays queued
	if err := e.st.CancelStatement(bg, st.ID); err != nil {
		t.Fatal(err)
	}
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = nil })
	e.now = e.now.Add(time.Hour)
	e.svc.Work()
	if n := len(e.smt.Messages()); n != 0 {
		t.Fatalf("%d emails left after the cancel", n)
	}
	if got, _ := e.st.GetDelivery(bg, d.ID); got.State != "dismissed" {
		t.Fatalf("%+v", got)
	}
	if err := e.svc.RetryDelivery(bg, d.ID); err == nil {
		t.Fatal("retry of a cancelled statement's email")
	}
}

// A template that fails for one recipient is rendered again on retry, never sent empty.
func TestRetryRendersAgainAndNeverSendsEmpty(t *testing.T) {
	e := newEnv(t)
	e.price()
	peter := e.person("Peter", "peter@example.org", true)
	e.charge(peter, local(2026, 11, 5, 18, 0), 10000)
	if err := e.st.SetSettings(bg, map[string]string{"email.subject": `{% if person.name == "Peter" %}{{ nothing.x.y }}{% endif %}Bill`, "email.body": "<p>{{ person.name }}</p>"}, "t"); err != nil {
		t.Fatal(err)
	}
	e.schedule(1, "08:00")
	e.now = local(2027, 1, 1, 8, 1).UTC()
	e.svc.RunDue(bg)
	ms := e.statementEmails()
	if len(ms) != 1 || ms[0].State != "failed" || ms[0].Body != "" {
		t.Fatalf("%+v", ms)
	}
	if err := e.svc.RetryDelivery(bg, ms[0].ID); err == nil {
		t.Fatal("retry succeeded although the template still fails")
	}
	e.svc.Work()
	if len(e.smt.Messages()) != 0 {
		t.Fatal("an unrendered email was sent")
	}
	if err := e.st.SetSettings(bg, map[string]string{"email.subject": "Bill for {{ person.name }}", "email.body": "<p>{{ person.name }}</p>"}, "t"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RetryDelivery(bg, ms[0].ID); err != nil {
		t.Fatal(err)
	}
	e.svc.Work()
	got := e.smt.Messages()
	if len(got) != 1 || !strings.Contains(got[0].Data, "Peter") || strings.Contains(got[0].Data, "Subject: \r\n") {
		t.Fatalf("%+v", got)
	}
	// the store alone refuses to queue an empty message too
	id, _ := e.st.QueueDelivery(bg, store.Delivery{Purpose: "notification", Type: "email", Trigger: "event", Recipient: "a@example.org", State: "failed", LastError: "x"})
	if err := e.st.Retry(bg, id); err == nil {
		t.Fatal("empty message queued")
	}
}

// The server got the whole message but the final answer is missing: no resend, shown for a decision, same Message-ID later.
func TestLostFinalAnswerIsUnknownNotResent(t *testing.T) {
	e := newEnv(t)
	e.smt.Configure(func(s *smtptest.Server) { s.DropAfterData = true })
	id, _ := e.st.QueueDelivery(bg, store.Delivery{Purpose: "statement", Type: "email", Trigger: "manual", Recipient: "a@example.org", Subject: "s", Body: "<p>b</p>"})
	e.svc.Work()
	got, _ := e.st.GetDelivery(bg, id)
	if got.State != "unknown" || !strings.Contains(got.LastError, "may have been delivered") {
		t.Fatalf("%+v", got)
	}
	e.now = e.now.Add(3 * time.Hour)
	e.svc.Work()
	if e.smt.DataCommands() != 1 {
		t.Fatalf("sent again by itself: %d DATA commands", e.smt.DataCommands())
	}
	if st := e.metrics(); st.EmailUnresolved["unknown"] != 1 {
		t.Fatalf("%+v", st)
	}
	// a decision to send again keeps the Message-ID so email clients can fold the duplicate
	e.smt.Configure(func(s *smtptest.Server) { s.DropAfterData = false })
	first := e.smt.Messages()[0].Data
	if err := e.st.Retry(bg, id); err != nil {
		t.Fatal(err)
	}
	e.svc.Work()
	ms := e.smt.Messages()
	if len(ms) != 2 || msgID(ms[0].Data) == "" || msgID(ms[0].Data) != msgID(ms[1].Data) || first != ms[0].Data {
		t.Fatalf("Message-ID changed: %q %q", msgID(ms[0].Data), msgID(ms[len(ms)-1].Data))
	}
}

func msgID(data string) string {
	for _, l := range strings.Split(strings.ReplaceAll(data, "\r", ""), "\n") {
		if strings.HasPrefix(l, "Message-ID:") {
			return l
		}
	}
	return ""
}

// A temporary failure retries with the same Message-ID.
func TestMessageIDIsStableAcrossAttempts(t *testing.T) {
	e := newEnv(t)
	n := 0
	e.smt.Configure(func(s *smtptest.Server) {
		s.OnData = func() string {
			n++
			if n == 1 {
				return "451 later"
			}
			return ""
		}
	})
	id, _ := e.st.QueueDelivery(bg, store.Delivery{Purpose: "statement", Type: "email", Trigger: "manual", Recipient: "a@example.org", Subject: "s", Body: "<p>b</p>"})
	e.svc.Work()
	e.now = e.now.Add(time.Hour)
	e.svc.Work()
	if got, _ := e.st.GetDelivery(bg, id); got.State != "sent" || len(e.smt.Messages()) != 1 {
		t.Fatalf("%+v", got)
	}
	if d, _ := e.st.GetDelivery(bg, id); !strings.Contains(msgID(e.smt.Messages()[0].Data), d.ExtID) || len(d.ExtID) != 36 {
		t.Fatal(msgID(e.smt.Messages()[0].Data))
	}
}

// Saving the schedule again, e.g. together with the BCC list, must not swallow a missed run.
func TestSavingScheduleUnchangedKeepsMissedRun(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	e.schedule(1, "08:00")
	e.now = local(2027, 1, 1, 9, 0).UTC() // the backend was down at 08:00 and just came back
	e.schedule(1, "08:00")                // the UI saves the unchanged schedule together with a new BCC list
	e.svc.RunDue(bg)
	if len(e.statementEmails()) != 1 {
		t.Fatal("the missed run was swallowed")
	}
	// moving it, or switching it on, still does not run a past month
	e.schedule(2, "08:00")
	e.svc.RunDue(bg)
	if len(e.statementEmails()) != 1 {
		t.Fatal("moving the schedule ran a past month")
	}
}

// Old deliveries are dropped before the workers start.
func TestStartExpiresBeforeWorking(t *testing.T) {
	e := newEnv(t)
	hk := newHook(t)
	e.webhook(hk.srv.URL+"/x", "card.rejected")
	_, _ = e.st.QueueDelivery(bg, store.Delivery{Purpose: "notification", Type: "webhook", Trigger: "event", ChannelName: "x", Recipient: hk.srv.URL, Body: "{}", EventType: "card.rejected"})
	e.now = e.now.Add(48 * time.Hour)
	if d, _ := e.st.Claim(bg, 0); d != nil {
		t.Fatalf("an old delivery was claimed: %+v", d)
	}
}

// P2-6: a test email sends only its own delivery and never drains the queue
func TestTestEmailTouchesOnlyItsOwnDelivery(t *testing.T) {
	e := newEnv(t)
	other, err := e.st.QueueDelivery(bg, store.Delivery{Purpose: "notification", Type: "email", Trigger: "event", Recipient: "x@example.org", Subject: "queued", Body: "<p>x</p>"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SendTest(bg, "me@example.org", nil, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(e.smt.Messages()); n != 1 {
		t.Fatalf("%d emails sent", n)
	}
	if d, _ := e.st.GetDelivery(bg, other); d.State != "pending" {
		t.Fatalf("an unrelated delivery was sent: %+v", d)
	}
}

// B5: the event an unresolved delivery needs survives pruning
func TestPruneKeepsEventsOfUnresolvedDeliveries(t *testing.T) {
	e := newEnv(t)
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "451 try later" } })
	e.channel(store.Channel{Name: "m", Type: "email", Events: []string{"session.started"}, Config: store.ChannelConfig{To: []string{"a@example.org"}}})
	e.price()
	anna := e.person("Anna", "", false)
	e.charge(anna, local(2026, 12, 1, 9, 0), 1000)
	e.pump()
	if err := e.st.PruneNotify(bg, e.now.AddDate(1, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if evs, _ := e.st.ListEvents(bg, "session.started", nil, nil, 10); len(evs) == 0 {
		t.Fatal("the event of an unresolved delivery was pruned")
	}
}
