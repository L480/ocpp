package notify

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// R12: BCC and schedule are validated together and stored together
func TestEmailSettingsAreStoredTogether(t *testing.T) {
	e := newEnv(t)
	bcc := []string{"audit@example.org"}
	err := e.svc.SaveEmailSettings(bg, EmailPatch{BCC: &bcc, Schedule: &Schedule{Enabled: true, Day: 31, Time: "08:00"}})
	if err == nil {
		t.Fatal("invalid schedule accepted")
	}
	if m := e.svc.emailSettings(bg); len(m.BCC) != 0 || m.Schedule.Enabled {
		t.Fatalf("a rejected request stored %+v", m)
	}
	e.must(e.svc.SaveEmailSettings(bg, EmailPatch{BCC: &bcc, Schedule: &Schedule{Enabled: true, Day: 5, Time: "08:00"}}))
	if m := e.svc.emailSettings(bg); len(m.BCC) != 1 || m.Schedule.Day != 5 {
		t.Fatalf("%+v", m)
	}
}

func (e *env) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

// R11: the default text names the months of the sessions, and a paid statement is not asked for
func TestDefaultStatementTextPeriodAndPaid(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.now = local(2027, 3, 3, 10, 0).UTC()
	e.charge(anna, local(2026, 12, 20, 18, 0), 10000)
	e.charge(anna, local(2027, 2, 10, 18, 0), 10000)
	st, err := e.st.CreateStatement(bg, anna, "2027-02-28", "")
	e.must(err)
	d, err := e.svc.EmailStatement(bg, st.ID)
	e.must(err)
	if !strings.Contains(d.Subject, "December 2026 – February 2027") || !strings.Contains(d.Body, "The amount due is") {
		t.Fatalf("%q", d.Subject)
	}
	e.must(e.st.SetPaid(bg, st.ID, true))
	d, err = e.svc.EmailStatement(bg, st.ID)
	e.must(err)
	if strings.Contains(d.Body, "amount due") || !strings.Contains(d.Body, "already paid") {
		t.Fatal(d.Body)
	}
}

// R14: a cancelled statement is never queued, a channel test reaches every recipient
func TestManualEmailAndChannelTest(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.now = local(2026, 12, 3, 10, 0).UTC()
	e.charge(anna, local(2026, 12, 2, 18, 0), 10000)
	st, err := e.st.CreateStatement(bg, anna, "2026-12-31", "")
	e.must(err)
	e.must(e.st.CancelStatement(bg, st.ID))
	if _, err := e.st.QueueDeliveries(bg, store.Delivery{Purpose: "statement", Type: "email", Trigger: "manual", StatementID: &st.ID, Recipient: "anna@example.org", Subject: "s", Body: "b"}); err == nil {
		t.Fatal("a cancelled statement was queued")
	}
	id := e.channel(store.Channel{Name: "team", Type: "email", Events: []string{"session.completed"}, Config: store.ChannelConfig{To: []string{"a@example.org", "b@example.org"}}})
	c, _ := e.st.GetChannel(bg, id)
	d, err := e.svc.TestChannel(bg, c)
	if err != nil || d.State != "sent" || len(e.smt.Messages()) != 2 {
		t.Fatalf("%+v %v %d", d, err, len(e.smt.Messages()))
	}
}

// R14: Retry-After as an HTTP date
func TestRetryAfterDate(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{"120": 2 * time.Minute, now.Add(90 * time.Second).Format(http.TimeFormat): 90 * time.Second, "soon": 0, now.Add(-time.Hour).Format(http.TimeFormat): 0} {
		if got := retryAfter(v, now); got != want {
			t.Errorf("%q: %v want %v", v, got, want)
		}
	}
}

// R13: failed and unknown deliveries stay in the list however many newer ones there are
func TestFailedDeliveriesAreNeverCutOff(t *testing.T) {
	e := newEnv(t)
	first, err := e.st.QueueDelivery(bg, store.Delivery{Purpose: "statement", Type: "email", Trigger: "manual", Recipient: "a@example.org", Subject: "s", Body: "b", State: "failed", LastError: "boom"})
	e.must(err)
	for i := 0; i < 5; i++ {
		_, err := e.st.QueueDelivery(bg, store.Delivery{Purpose: "test", Type: "email", Trigger: "test", Recipient: "a@example.org", Subject: "s", Body: "b"})
		e.must(err)
	}
	l, err := e.st.ListDeliveries(bg, store.DeliveryFilter{Scope: "email", Limit: 2})
	e.must(err)
	found := false
	for _, d := range l {
		found = found || d.ID == first
	}
	if !found || len(l) != 3 {
		t.Fatalf("%d entries, the failed one found: %v", len(l), found)
	}
}

// R15: the person filter applies to events about a session or statement only
func TestPersonFilterOnlyForPersonEvents(t *testing.T) {
	c := store.Channel{Enabled: true, PersonIDs: []int64{7}, Events: []string{"session.completed", "card.rejected"}}
	if !matches(c, store.Event{Type: "card.rejected"}) {
		t.Fatal("a card event was filtered by person")
	}
	if matches(c, store.Event{Type: "session.completed", PersonID: 8}) || !matches(c, store.Event{Type: "session.completed", PersonID: 7}) {
		t.Fatal("session events must follow the person")
	}
}
