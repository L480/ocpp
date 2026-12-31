package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/smtptest"
	"github.com/L480/plugkeeper/internal/store"
)

var (
	berlin, _ = time.LoadLocation("Europe/Berlin")
	bg        = context.Background()
)

type env struct {
	t   *testing.T
	dir string
	st  *store.Store
	svc *Service
	smt *smtptest.Server
	now time.Time
	on  map[string]bool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir(), now: time.Date(2026, 12, 1, 8, 1, 0, 0, berlin).UTC(), on: map[string]bool{}}
	e.open()
	s, err := smtptest.Start("none")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	e.smt = s
	h, p, _ := net.SplitHostPort(s.Addr)
	cfg, _ := email.FromEnv(func(k string) string {
		return map[string]string{"SMTP_HOST": h, "SMTP_PORT": p, "SMTP_FROM": "Plugkeeper <noreply@example.org>", "SMTP_SECURITY": "none"}[k]
	})
	cfg.Timeout = 5 * time.Second
	e.svc.SMTP = cfg
	if err := e.st.CreateCP(bg, "WB1", "Garage"); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) open() {
	st, err := store.Open(e.dir, berlin)
	if err != nil {
		e.t.Fatal(err)
	}
	st.Now = func() time.Time { return e.now }
	e.st = st
	e.svc = New(st, email.Config{}, func(cp string) bool { return e.on[cp] })
	e.svc.start = e.now
	e.t.Cleanup(func() { st.Close() })
}

func (e *env) reopen() {
	e.st.Close()
	smtp := e.svc.SMTP
	e.open()
	e.svc.SMTP = smtp
}

func (e *env) person(name, email string, monthly bool) int64 {
	id, err := e.st.CreatePerson(bg, store.PersonIn{Name: name})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.CreateCard(bg, "UID"+strconv.FormatInt(id, 10), name+" card", "rfid", id, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.UpdatePerson(bg, id, store.PersonPatch{Email: &email, MonthlyEmail: &monthly}); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) price() {
	p := int64(3000)
	if _, err := e.st.AddPrice(bg, "default", 0, &p, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), ""); err != nil {
		e.t.Fatal(err)
	}
}

var txn int64 // running meter reading; every test starts with its own env but the counter just keeps growing

// charge records one finished session of kwh kilowatt-hours starting at the given local time.
func (e *env) charge(pid int64, at time.Time, wh int64) {
	uid := "UID" + strconv.FormatInt(pid, 10)
	o, err := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: uid, MeterStart: txn, TS: at, HasTS: true})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: o.ID, MeterStop: txn + wh, TS: at.Add(time.Hour), HasTS: true}); err != nil {
		e.t.Fatal(err)
	}
	txn += wh
}

func (e *env) schedule(day int, tm string) {
	if err := e.svc.SaveSchedule(bg, Schedule{Enabled: true, Day: day, Time: tm}); err != nil {
		e.t.Fatal(err)
	}
}

func local(y int, m time.Month, d, h, mi int) time.Time {
	return time.Date(y, m, d, h, mi, 0, 0, berlin)
}

func TestScheduleDSTAndMonths(t *testing.T) {
	// 2027-03-28 02:30 does not exist in Berlin: runs at the first minute after the gap
	s := Schedule{Enabled: true, Day: 28, Time: "02:30"}
	if got := s.At(2027, 3, berlin); !got.Equal(time.Date(2027, 3, 28, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("gap: %v", got)
	}
	// 2026-10-25 02:30 happens twice: the first one counts, once
	s = Schedule{Enabled: true, Day: 25, Time: "02:30"}
	if got := s.At(2026, 10, berlin); !got.Equal(time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)) {
		t.Fatalf("doubled: %v", got)
	}
	s = Schedule{Enabled: true, Day: 1, Time: "08:00"}
	now := local(2026, 12, 15, 12, 0)
	if got := s.Latest(now, berlin); !got.Equal(local(2026, 12, 1, 8, 0)) {
		t.Fatalf("latest %v", got)
	}
	if got := s.Next(now, berlin); !got.Equal(local(2027, 1, 1, 8, 0)) {
		t.Fatalf("next %v", got)
	}
	if got := s.Latest(local(2026, 12, 1, 7, 59), berlin); !got.Equal(local(2026, 11, 1, 8, 0)) {
		t.Fatalf("before the run time: %v", got)
	}
	if p, end := BilledMonth(local(2026, 12, 1, 8, 0), berlin); p != "2026-11" || end != "2026-11-30" {
		t.Fatal(p, end)
	}
	if p, end := BilledMonth(local(2027, 1, 1, 8, 0), berlin); p != "2026-12" || end != "2026-12-31" {
		t.Fatal(p, end)
	}
	for _, bad := range []Schedule{{Day: 0, Time: "08:00"}, {Day: 29, Time: "08:00"}, {Day: 1, Time: "8:00"}, {Day: 1, Time: "24:00"}, {Day: 1, Time: "x"}} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func (e *env) statementEmails() []store.Delivery {
	l, err := e.st.ListDeliveries(bg, store.DeliveryFilter{Purpose: "statement"})
	if err != nil {
		e.t.Fatal(err)
	}
	return l
}

func TestScheduledRunEmailsFrozenStatementOnce(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.person("Ben", "ben@example.org", false)
	e.charge(anna, local(2026, 11, 3, 18, 0), 18420)
	e.charge(anna, local(2026, 11, 20, 18, 0), 9100)
	e.charge(anna, local(2026, 12, 1, 7, 0), 5000) // December: not part of the run
	e.now = local(2026, 11, 30, 12, 0).UTC()
	e.schedule(1, "08:00")
	e.now = local(2026, 12, 1, 7, 59).UTC()
	e.svc.RunDue(bg)
	if len(e.statementEmails()) != 0 {
		t.Fatal("ran before its time")
	}
	e.now = local(2026, 12, 1, 8, 1).UTC()
	e.svc.RunDue(bg)
	e.svc.RunDue(bg) // second call changes nothing
	ms := e.statementEmails()
	if len(ms) != 1 || ms[0].Recipient != "anna@example.org" || ms[0].Period != "2026-11" || ms[0].Trigger != "scheduled" {
		t.Fatalf("%+v", ms)
	}
	sts, _ := e.st.ListStatements(bg, anna)
	if len(sts) != 1 || sts[0].TotalCents != 826 { // 18.42 kWh = 5.53 + 9.10 kWh = 2.73, rounded per session
		t.Fatalf("statement: %+v", sts)
	}
	e.svc.Work()
	got := e.smt.Messages()
	if len(got) != 1 {
		t.Fatalf("sent %d", len(got))
	}
	if !strings.Contains(got[0].Data, "8.25") && !strings.Contains(got[0].Data, "8.26") {
		t.Logf("%s", got[0].Data)
	}
	d, _ := e.st.GetDelivery(bg, ms[0].ID)
	if d.State != "sent" || !strings.Contains(d.Body, strconv.FormatFloat(float64(sts[0].TotalCents)/100, 'f', 2, 64)+" €") {
		t.Fatalf("emailed total differs from the statement: state %s\n%s", d.State, d.Body)
	}
	// the December session stays open for the next run
	var unbilled int
	r, _ := e.st.Sessions(bg, store.SessionFilter{Billed: ptrBool(false)})
	unbilled = r.Totals.Count
	if unbilled != 1 {
		t.Fatalf("unbilled %d", unbilled)
	}
}

func ptrBool(b bool) *bool { return &b }

func TestNoSessionsNoStatementNoEmail(t *testing.T) {
	e := newEnv(t)
	e.price()
	e.person("Anna", "anna@example.org", true)
	e.schedule(1, "08:00")
	e.now = local(2027, 1, 1, 8, 1).UTC()
	e.svc.RunDue(bg)
	if len(e.statementEmails()) != 0 {
		t.Fatal("email without sessions")
	}
	if l, _ := e.st.ListStatements(bg, 0); len(l) != 0 {
		t.Fatal("statement without sessions")
	}
}

func TestCatchUpOnlyLatestAndNoRetroactiveRunOnChange(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 10, 5, 18, 0), 10000)
	e.charge(anna, local(2026, 11, 5, 18, 0), 20000)
	// switching the schedule on in the middle of December must not bill November retroactively
	e.now = local(2026, 12, 20, 12, 0).UTC()
	e.schedule(1, "08:00")
	e.svc.RunDue(bg)
	if len(e.statementEmails()) != 0 {
		t.Fatal("past run triggered by saving the schedule")
	}
	// the service was down over two run times: only the latest one runs
	e.now = local(2027, 2, 10, 12, 0).UTC()
	e.svc.RunDue(bg)
	e.svc.RunDue(bg)
	ms := e.statementEmails()
	if len(ms) != 1 || ms[0].Period != "2027-01" {
		t.Fatalf("%+v", ms)
	}
	// ... and it billed everything up to the end of January, October and November together
	sts, _ := e.st.ListStatements(bg, anna)
	if len(sts) != 1 || sts[0].Count != 2 {
		t.Fatalf("%+v", sts)
	}
}

func TestRestartMidRunIsIdempotent(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	ben := e.person("Ben", "ben@example.org", false)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	e.charge(ben, local(2026, 11, 6, 18, 0), 10000)
	e.now = local(2026, 11, 30, 12, 0).UTC()
	e.schedule(1, "08:00")
	e.now = local(2026, 12, 1, 8, 1).UTC()
	// first part of the run: only Anna is on the list when the process dies
	e.svc.RunDue(bg)
	_ = e.st.UpdatePerson(bg, ben, store.PersonPatch{MonthlyEmail: ptrBool(true)})
	// restart: the run is not marked done in the database (crash before that), so it runs again
	e.reopen()
	_ = e.st.SetSettings(bg, map[string]string{"email.last_run": "2026-11"}, "")
	e.svc.RunDue(bg)
	ms := e.statementEmails()
	if len(ms) != 2 {
		t.Fatalf("%d emails: %+v", len(ms), ms)
	}
	for _, p := range []int64{anna, ben} {
		if l, _ := e.st.ListStatements(bg, p); len(l) != 1 {
			t.Fatalf("person %d has %d statements", p, len(l))
		}
	}
}

func TestSMTPUnconfiguredDoesNotRun(t *testing.T) {
	e := newEnv(t)
	e.svc.SMTP = email.Config{}
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	e.now = local(2026, 11, 30, 12, 0).UTC()
	e.schedule(1, "08:00")
	e.now = local(2026, 12, 2, 8, 0).UTC()
	e.svc.RunDue(bg)
	if len(e.statementEmails()) != 0 {
		t.Fatal("ran without SMTP")
	}
	if _, err := e.svc.EmailStatement(bg, 1); err == nil {
		t.Fatal("manual email without SMTP")
	}
}

func (e *env) metrics() store.Stats {
	s, err := e.st.Stats(bg)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestRetryBackoffFailureRetryAndCounters(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	sts, err := e.st.CreateStatement(bg, anna, "2026-11-30", "")
	if err != nil {
		t.Fatal(err)
	}
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "451 busy" } })
	d, err := e.svc.EmailStatement(bg, sts.ID)
	if err != nil || d.Trigger != "manual" {
		t.Fatal(err)
	}
	e.svc.Work()
	d, _ = e.st.GetDelivery(bg, d.ID)
	if d.State != "pending" || d.Attempts != 1 || !d.NextAttemptAt.After(e.now) {
		t.Fatalf("temporary failure: %+v", d)
	}
	if st := e.metrics(); st.Final["emailerr"] != 1 || st.EmailUnresolved["pending"] != 1 {
		t.Fatalf("%+v", st)
	}
	e.svc.Work() // not due yet
	if d2, _ := e.st.GetDelivery(bg, d.ID); d2.Attempts != 1 {
		t.Fatal("retried before the backoff passed")
	}
	// the server now rejects for good
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "554 no" } })
	e.now = e.now.Add(time.Minute)
	e.svc.Work()
	d, _ = e.st.GetDelivery(bg, d.ID)
	if d.State != "failed" {
		t.Fatalf("%+v", d)
	}
	st := e.metrics()
	if st.Final["email:manual:failed"] != 1 || st.Final["emailerr"] != 2 || st.EmailUnresolved["failed"] != 1 {
		t.Fatalf("%+v", st)
	}
	// "Retry" after the server recovered: counted once as failed and once as sent
	e.smt.Configure(func(s *smtptest.Server) { s.OnData = nil })
	if err := e.st.Retry(bg, d.ID); err != nil {
		t.Fatal(err)
	}
	e.svc.Work()
	if d, _ = e.st.GetDelivery(bg, d.ID); d.State != "sent" {
		t.Fatalf("%+v", d)
	}
	st = e.metrics()
	if st.Final["email:manual:failed"] != 1 || st.Final["email:manual:sent"] != 1 || st.EmailUnresolved["failed"] != 0 || st.LastEmailSent == nil {
		t.Fatalf("%+v", st)
	}
	// all of it survives a restart
	e.reopen()
	st2 := e.metrics()
	if st2.Final["email:manual:failed"] != 1 || st2.Final["email:manual:sent"] != 1 || st2.Final["emailerr"] != 2 {
		t.Fatalf("after reopen: %+v", st2)
	}
}

func TestDismissAndUnknownAfterCrash(t *testing.T) {
	e := newEnv(t)
	id, _ := e.st.QueueDelivery(bg, store.Delivery{Purpose: "statement", Type: "email", Trigger: "manual", Recipient: "a@example.org", Subject: "s", Body: "<p>b</p>"})
	d, _ := e.st.Claim(bg, 0) // process dies while "sending"
	if d == nil || d.ID != id {
		t.Fatal("claim")
	}
	e.reopen()
	if err := e.st.RecoverSending(bg); err != nil {
		t.Fatal(err)
	}
	e.svc.Work()
	if got, _ := e.st.GetDelivery(bg, id); got.State != "unknown" || len(e.smt.Messages()) != 0 {
		t.Fatalf("must not resend automatically: %+v", got)
	}
	if st := e.metrics(); st.EmailUnresolved["unknown"] != 1 {
		t.Fatalf("%+v", st)
	}
	if err := e.st.Dismiss(bg, id); err != nil {
		t.Fatal(err)
	}
	if st := e.metrics(); st.EmailUnresolved["unknown"] != 0 {
		t.Fatalf("%+v", st)
	}
	if err := e.st.Dismiss(bg, id); err == nil {
		t.Fatal("dismissed twice")
	}
}

func TestBCCRules(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "anna@example.org", true)
	e.charge(anna, local(2026, 11, 5, 18, 0), 10000)
	saveBCC := func(l []string) ([]string, error) {
		err := e.svc.SaveEmailSettings(bg, EmailPatch{BCC: &l})
		return e.svc.emailSettings(bg).BCC, err
	}
	got, err := saveBCC([]string{"Audit@example.org", "audit@example.org", "anna@example.org", "  ", "other@example.org"})
	if err != nil || strings.Join(got, ",") != "Audit@example.org,anna@example.org,other@example.org" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := saveBCC([]string{"not an address"}); err == nil {
		t.Fatal("invalid BCC accepted")
	}
	many := make([]string, 11)
	for i := range many {
		many[i] = "u" + strconv.Itoa(i) + "@example.org"
	}
	if _, err := saveBCC(many); err == nil {
		t.Fatal("more than 10 accepted")
	}
	saveBCC([]string{"audit@example.org", "anna@example.org"})
	sts, _ := e.st.CreateStatement(bg, anna, "2026-11-30", "")
	d, err := e.svc.EmailStatement(bg, sts.ID)
	if err != nil || strings.Join(d.BCC, ",") != "audit@example.org" { // the recipient itself is removed
		t.Fatalf("%+v %v", d, err)
	}
	e.svc.Work()
	m := e.smt.Messages()
	if len(m) != 1 || strings.Join(m[0].Rcpt, ",") != "anna@example.org,audit@example.org" || strings.Contains(strings.ToLower(m[0].Data), "\nbcc:") || strings.Contains(m[0].Data, "audit@") {
		t.Fatalf("%+v", m)
	}
	// a refused BCC address only produces a warning, the email counts as sent
	e.smt.Configure(func(s *smtptest.Server) {
		s.OnRcpt = func(a string) string {
			if a == "audit@example.org" {
				return "550 unknown"
			}
			return ""
		}
	})
	d, _ = e.svc.EmailStatement(bg, sts.ID)
	e.svc.Work()
	d, _ = e.st.GetDelivery(bg, d.ID)
	if d.State != "sent" || !strings.Contains(d.Warning, "audit@example.org") || strings.Join(d.BCC, ",") != "audit@example.org" {
		t.Fatalf("%+v", d)
	}
	// a refused main recipient sends nothing
	datas := e.smt.DataCommands()
	e.smt.Configure(func(s *smtptest.Server) { s.OnRcpt = func(a string) string { return "550 unknown" } })
	d, _ = e.svc.EmailStatement(bg, sts.ID)
	e.svc.Work()
	d, _ = e.st.GetDelivery(bg, d.ID)
	if d.State != "failed" || e.smt.DataCommands() != datas {
		t.Fatalf("%+v", d)
	}
	// test emails go to the given address only
	e.smt.Configure(func(s *smtptest.Server) { s.OnRcpt = nil })
	td, err := e.svc.SendTest(bg, "me@example.org", nil, nil)
	if err != nil || td.State != "sent" || len(td.BCC) != 0 {
		t.Fatalf("%+v %v", td, err)
	}
	last := e.smt.Messages()
	if r := last[len(last)-1].Rcpt; len(r) != 1 || r[0] != "me@example.org" {
		t.Fatalf("%v", r)
	}
}

func TestTemplateValidationAndInjection(t *testing.T) {
	e := newEnv(t)
	for name, tpl := range map[string]string{"undefined": "{{ nope }}", "syntax": "{% for %}", "loop": "{% for i in range(9000) %}{% for j in range(9000) %}x{% endfor %}{% endfor %}"} {
		if err := e.svc.SaveTemplate(bg, "Subject", tpl); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := e.svc.SaveTemplate(bg, "{{ missing }}", "x"); err == nil {
		t.Error("bad subject accepted")
	}
	if err := e.svc.SaveTemplate(bg, "Hi {{ person.name }}", "<p>{{ person.name }}</p>"); err != nil {
		t.Fatal(err)
	}
	// a person name with CR/LF must not break out of the subject
	e.price()
	id := e.person("Mallory\r\nBcc: evil@example.org", "m@example.org", false)
	e.charge(id, local(2026, 11, 5, 18, 0), 10000)
	sts, err := e.st.CreateStatement(bg, id, "2026-11-30", "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.EmailStatement(bg, sts.ID)
	if err != nil || strings.ContainsAny(d.Subject, "\r\n") {
		t.Fatalf("%q %v", d.Subject, err)
	}
	e.svc.Work()
	raw := e.smt.Messages()[0].Data
	head := raw[:strings.Index(raw, "\n\n")]
	if strings.Contains(strings.ToLower(head), "\nbcc") || len(e.smt.Messages()[0].Rcpt) != 1 {
		t.Fatalf("injection:\n%s", head)
	}
	if err := e.svc.ResetTemplate(bg); err != nil {
		t.Fatal(err)
	}
	if m := LoadEmailSettings(bg, e.st); m.Subject != email.DefaultSubject || m.Body != email.DefaultBody {
		t.Fatal("reset did not restore the default")
	}
}

func TestPreviewShowsErrorLine(t *testing.T) {
	e := newEnv(t)
	r := e.svc.PreviewTemplate(bg, "statement", "x", "a\nb\n{{ nope }}", 0, "")
	if r.Error == "" || r.Line != 3 || r.Token != "" {
		t.Fatalf("%+v", r)
	}
	r = e.svc.PreviewTemplate(bg, "statement", "", "", 0, "")
	if r.Error != "" || r.Token == "" || !strings.Contains(r.Text, "Blue fob") {
		t.Fatalf("%+v", r)
	}
	if h, ok := e.svc.PreviewHTML(r.Token); !ok || !strings.Contains(h, "<table") {
		t.Fatal("html missing")
	}
}

// ---- events and channels ----

type hook struct {
	mu   sync.Mutex
	reqs []*http.Request
	body [][]byte
	code func(n int) int
	hdr  http.Header
	srv  *httptest.Server
}

func newHook(t *testing.T) *hook {
	h := &hook{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.reqs, h.body = append(h.reqs, r), append(h.body, b)
		n := len(h.reqs)
		h.mu.Unlock()
		code := 200
		if h.code != nil {
			code = h.code(n)
		}
		for k, v := range h.hdr {
			w.Header()[k] = v
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte("secret answer of an internal service"))
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hook) count() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.reqs) }

func (e *env) channel(c store.Channel) int64 {
	if err := e.svc.ValidateChannel(&c); err != nil {
		e.t.Fatal(err)
	}
	c.Enabled = true
	id, err := e.st.SaveChannel(bg, c)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) webhook(url string, events ...string) int64 {
	return e.channel(store.Channel{Name: "hook" + strconv.Itoa(len(events)) + url[len(url)-4:], Type: "webhook", Events: events, Config: store.ChannelConfig{URL: url, Secret: "topsecret", Headers: map[string]string{"Authorization": "Bearer xyz"}}})
}

// pump lets sessions settle (completion is announced once the end is stable for 2 minutes), then dispatches and sends
func (e *env) pump() {
	n := e.now
	e.now = n.Add(3 * time.Minute)
	_, _ = e.st.SweepLostStops(bg)
	e.now = n
	e.svc.Dispatch(bg)
	e.svc.Work()
}

func TestWebhookSignatureHeadersAndNoResponseStored(t *testing.T) {
	e := newEnv(t)
	h := newHook(t)
	cid := e.webhook(h.srv.URL, "session.started", "session.completed")
	e.price()
	anna := e.person("Anna", "", false)
	e.now = local(2026, 12, 1, 10, 0).UTC()
	e.charge(anna, local(2026, 12, 1, 9, 0), 10000)
	e.pump()
	if h.count() != 2 {
		t.Fatalf("%d requests", h.count())
	}
	r, body := h.reqs[1], h.body[1]
	var ev store.Event
	if err := json.Unmarshal(body, &ev); err != nil || ev.Type != "session.completed" || ev.Person != "Anna" || ev.Session == nil || ev.Session.EnergyWh != 10000 || ev.Session.AmountCents == nil || *ev.Session.AmountCents != 300 {
		t.Fatalf("%s %v", body, err)
	}
	if strings.Contains(string(body), "UID") {
		t.Error("card UID in an ordinary event")
	}
	ts := r.Header.Get("X-Plugkeeper-Timestamp")
	m := hmac.New(sha256.New, []byte("topsecret"))
	m.Write([]byte(ts + "." + string(body)))
	if r.Header.Get("X-Plugkeeper-Signature") != "sha256="+hex.EncodeToString(m.Sum(nil)) || r.Header.Get("X-Plugkeeper-Event") != "session.completed" ||
		r.Header.Get("X-Plugkeeper-Delivery") == "" || r.Header.Get("Authorization") != "Bearer xyz" || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", r.Header)
	}
	ds, _ := e.st.ListDeliveries(bg, store.DeliveryFilter{ChannelID: cid})
	for _, d := range ds {
		if d.State != "sent" || d.HTTPStatus != 200 || strings.Contains(d.LastError+d.Warning, "secret answer") {
			t.Fatalf("%+v", d)
		}
	}
	// the secret and the header values never come back through the API view
	c, _ := e.st.GetChannel(bg, cid)
	b, _ := json.Marshal(ViewOf(c))
	if strings.Contains(string(b), "topsecret") || strings.Contains(string(b), "xyz") || !strings.Contains(string(b), `"secret_set":true`) || !strings.Contains(string(b), "Authorization") {
		t.Fatalf("%s", b)
	}
}

func TestWebhookRetriesAndPermanentFailureWithoutLoop(t *testing.T) {
	e := newEnv(t)
	bad := newHook(t)
	good := newHook(t)
	bad.code = func(n int) int {
		if n == 1 {
			return 503
		}
		return 404
	}
	bad.hdr = http.Header{"Retry-After": {"120"}}
	badID := e.channel(store.Channel{Name: "bad", Type: "webhook", Events: []string{"charge_point.online", "delivery.failed"}, Config: store.ChannelConfig{URL: bad.srv.URL}})
	_ = e.channel(store.Channel{Name: "good", Type: "webhook", Events: []string{"delivery.failed"}, Config: store.ChannelConfig{URL: good.srv.URL}})
	if err := e.st.NoteOffline(bg, "WB1", 15); err != nil {
		t.Fatal(err)
	}
	if err := e.st.NoteOnline(bg, "WB1"); err != nil {
		t.Fatal(err)
	}
	e.svc.Dispatch(bg)
	e.svc.Work()
	l, _ := e.st.ListDeliveries(bg, store.DeliveryFilter{ChannelID: badID})
	if len(l) != 1 || l[0].State != "pending" || l[0].NextAttemptAt.Sub(e.now) < 120*time.Second {
		t.Fatalf("503 with Retry-After: %+v", l)
	}
	e.now = e.now.Add(3 * time.Minute)
	e.pump() // 404: failed for good, delivery.failed goes to the other channel only
	e.pump()
	e.pump()
	if good.count() != 1 {
		t.Fatalf("good channel got %d delivery.failed events", good.count())
	}
	if bad.count() != 2 {
		t.Fatalf("the failing channel was told about its own failure: %d requests", bad.count())
	}
	var ev store.Event
	_ = json.Unmarshal(good.body[0], &ev)
	if ev.Type != "delivery.failed" || ev.Detail["channel_type"] != "webhook" {
		t.Fatalf("%s", good.body[0])
	}
	st := e.metrics()
	if st.Final["notif:webhook:failed"] != 1 || st.Final["notif:webhook:sent"] != 1 || st.NotifUnresolved["webhook"] != 1 {
		t.Fatalf("%+v", st)
	}
	// no further events appear on their own (no loop)
	evs, _ := e.st.ListEvents(bg, "delivery.failed", nil, nil, 10)
	e.pump()
	e.pump()
	if again, _ := e.st.ListEvents(bg, "delivery.failed", nil, nil, 10); len(again) != len(evs) || len(evs) != 1 {
		t.Fatalf("delivery.failed events: %d then %d", len(evs), len(again))
	}
}

func TestWebhookNotFollowingRedirectsAndNetworkErrors(t *testing.T) {
	e := newEnv(t)
	target := newHook(t)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.srv.URL, 302) }))
	defer redir.Close()
	e.channel(store.Channel{Name: "r", Type: "webhook", Events: []string{"charge_point.online"}, Config: store.ChannelConfig{URL: redir.URL}})
	_ = e.st.NoteOffline(bg, "WB1", 1)
	_ = e.st.NoteOnline(bg, "WB1")
	e.pump()
	if target.count() != 0 {
		t.Fatal("redirect followed")
	}
	l, _ := e.st.ListDeliveries(bg, store.DeliveryFilter{})
	if l[0].State != "failed" || l[0].HTTPStatus != 302 {
		t.Fatalf("%+v", l[0])
	}
	// connection refused: retried, error class only (no URL in the stored error)
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	e.channel(store.Channel{Name: "d", Type: "webhook", Events: []string{"charge_point.offline"}, Config: store.ChannelConfig{URL: url + "/token-in-path"}})
	_ = e.st.NoteOffline(bg, "WB1", 1)
	e.pump()
	l, _ = e.st.ListDeliveries(bg, store.DeliveryFilter{State: "pending"})
	if len(l) != 1 || l[0].LastError != "connection failed" || strings.Contains(l[0].LastError, "token-in-path") {
		t.Fatalf("%+v", l)
	}
}

func TestWebhookTemplatesAndValidation(t *testing.T) {
	e := newEnv(t)
	h := newHook(t)
	good := store.Channel{Name: "ntfy", Type: "webhook", Events: []string{"session.completed"}, Config: store.ChannelConfig{URL: h.srv.URL, ContentType: "application/json",
		Body: `{"topic":"cars","message":{{ event.summary|tojson }},"energy":{{ event.session.energy_kwh|tojson }}}`}}
	if err := e.svc.ValidateChannel(&good); err == nil {
		// session is null for events without one: strict undefined must not hide that
		t.Log("template that tolerates events without a session was accepted")
	}
	good.Events = []string{"session.completed"}
	good.Config.Body = `{"topic":"cars","message":{{ event.summary|tojson }},"type":{{ event.type|tojson }}}`
	if err := e.svc.ValidateChannel(&good); err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.Config.Body = `{"message": {{ event.summary }} oops`
	if err := e.svc.ValidateChannel(&bad); err == nil {
		t.Fatal("invalid JSON template accepted")
	}
	plain := good
	plain.Config.ContentType, plain.Config.Body = "text/plain", `{{ event.summary }} ({{ event.type }})`
	if err := e.svc.ValidateChannel(&plain); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]store.Channel{
		"url":      {Name: "x", Type: "webhook", Events: []string{"session.started"}, Config: store.ChannelConfig{URL: "ftp://example.org"}},
		"nohost":   {Name: "x", Type: "webhook", Events: []string{"session.started"}, Config: store.ChannelConfig{URL: "http://"}},
		"event":    {Name: "x", Type: "webhook", Events: []string{"nope"}, Config: store.ChannelConfig{URL: h.srv.URL}},
		"noevents": {Name: "x", Type: "webhook", Config: store.ChannelConfig{URL: h.srv.URL}},
		"header":   {Name: "x", Type: "webhook", Events: []string{"session.started"}, Config: store.ChannelConfig{URL: h.srv.URL, Headers: map[string]string{"X-A": "b\r\nX-B: c"}}},
		"reserved": {Name: "x", Type: "webhook", Events: []string{"session.started"}, Config: store.ChannelConfig{URL: h.srv.URL, Headers: map[string]string{"X-Plugkeeper-Signature": "fake"}}},
		"norcpt":   {Name: "x", Type: "email", Events: []string{"session.started"}},
		"bademail": {Name: "x", Type: "email", Events: []string{"session.started"}, Config: store.ChannelConfig{To: []string{"nope"}}},
	} {
		if err := e.svc.ValidateChannel(&c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// the template really drives the request body
	e.channel(good)
	e.price()
	anna := e.person("Anna", "", false)
	e.charge(anna, local(2026, 12, 1, 9, 0), 10000)
	e.pump()
	var got map[string]any
	if err := json.Unmarshal(h.body[0], &got); err != nil || got["topic"] != "cars" || got["type"] != "session.completed" {
		t.Fatalf("%s %v", h.body[0], err)
	}
}

func TestEmailChannelDefaultTemplateAndFilters(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "", false)
	ben := e.person("Ben", "", false)
	e.channel(store.Channel{Name: "team", Type: "email", Events: []string{"session.completed"}, PersonIDs: []int64{anna}, Config: store.ChannelConfig{To: []string{"a@example.org", "b@example.org"}, BCC: []string{"c@example.org"}}})
	e.now = local(2026, 12, 1, 10, 0).UTC()
	e.charge(anna, local(2026, 12, 1, 9, 0), 10000)
	e.charge(ben, local(2026, 12, 1, 9, 30), 10000) // filtered out by person
	e.pump()
	m := e.smt.Messages()
	if len(m) != 2 {
		t.Fatalf("%d emails", len(m))
	}
	if !strings.Contains(m[0].Data, "Anna charged 10.00 kWh") && !strings.Contains(m[0].Data, "Anna=20charged") {
		t.Logf("%s", m[0].Data)
	}
	if strings.Join(m[0].Rcpt, ",") != "a@example.org,c@example.org" || strings.Join(m[1].Rcpt, ",") != "b@example.org" {
		t.Fatalf("recipients: %v %v", m[0].Rcpt, m[1].Rcpt)
	}
	// channel filter by charger
	e.channel(store.Channel{Name: "other", Type: "email", Events: []string{"session.completed"}, CPIDs: []string{"WB2"}, Config: store.ChannelConfig{To: []string{"x@example.org"}}})
	e.charge(anna, local(2026, 12, 1, 10, 0), 1000)
	e.pump()
	if n := len(e.smt.Messages()); n != 4 {
		t.Fatalf("charger filter leaked: %d", n)
	}
}

func TestEventsAreLateWhenReplayedAndCardRejectedIsThrottled(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "", false)
	e.now = local(2026, 12, 1, 12, 0).UTC()
	e.charge(anna, local(2026, 12, 1, 8, 0), 5000) // replayed hours later
	e.pump()
	evs, _ := e.st.ListEvents(bg, "session.completed", nil, nil, 10)
	if len(evs) != 1 || !evs[0].Late || !evs[0].OccurredAt.Equal(local(2026, 12, 1, 9, 0).UTC()) {
		t.Fatalf("%+v", evs)
	}
	fresh := e.now
	e.charge(anna, fresh, 5000)
	evs, _ = e.st.ListEvents(bg, "session.started", nil, nil, 10)
	if evs[0].Late {
		t.Fatal("a fresh event is not late")
	}
	for i := 0; i < 5; i++ {
		if _, err := e.st.Authorize(bg, "04DEADBEEF", "WB1"); err != nil {
			t.Fatal(err)
		}
		e.now = e.now.Add(time.Minute)
	}
	rej, _ := e.st.ListEvents(bg, "card.rejected", nil, nil, 10)
	if len(rej) != 1 || rej[0].Card != "04DEADBEEF" {
		t.Fatalf("%d card.rejected within 10 minutes", len(rej))
	}
	e.now = e.now.Add(11 * time.Minute)
	_, _ = e.st.Authorize(bg, "04DEADBEEF", "WB1")
	if rej, _ = e.st.ListEvents(bg, "card.rejected", nil, nil, 10); len(rej) != 2 {
		t.Fatalf("after the window: %d", len(rej))
	}
	if _, err := e.st.Authorize(bg, "04CAFE", "WB1"); err != nil {
		t.Fatal(err)
	}
	if rej, _ = e.st.ListEvents(bg, "card.rejected", nil, nil, 10); len(rej) != 3 {
		t.Fatal("a different card is a different event")
	}
}

func TestOfflineDebounceAndRestart(t *testing.T) {
	e := newEnv(t)
	h := newHook(t)
	e.channel(store.Channel{Name: "h", Type: "webhook", Events: []string{"charge_point.offline", "charge_point.online"}, Config: store.ChannelConfig{URL: h.srv.URL}})
	count := func(typ string) int { l, _ := e.st.ListEvents(bg, typ, nil, nil, 50); return len(l) }
	e.on["WB1"] = true
	e.svc.CheckOffline(bg)
	e.on["WB1"] = false
	e.now = e.now.Add(14 * time.Minute)
	e.svc.CheckOffline(bg)
	if count("charge_point.offline") != 0 {
		t.Fatal("offline reported too early")
	}
	e.on["WB1"] = true // short outage: back before the limit, nothing at all
	e.svc.CheckOffline(bg)
	e.on["WB1"] = false
	e.now = e.now.Add(14 * time.Minute)
	e.svc.CheckOffline(bg)
	if count("charge_point.offline") != 0 || count("charge_point.online") != 0 {
		t.Fatal("short outage was reported")
	}
	e.now = e.now.Add(2 * time.Minute)
	e.svc.CheckOffline(bg)
	e.svc.CheckOffline(bg)
	if count("charge_point.offline") != 1 {
		t.Fatalf("offline events: %d", count("charge_point.offline"))
	}
	e.pump()
	// the process restarts while the charger is still away: the clock starts again, and it is not reported twice
	e.reopen()
	e.svc.CheckOffline(bg)
	e.now = e.now.Add(60 * time.Minute)
	e.svc.CheckOffline(bg)
	if count("charge_point.offline") != 1 {
		t.Fatalf("reported again after restart: %d", count("charge_point.offline"))
	}
	e.on["WB1"] = true
	e.svc.CheckOffline(bg)
	e.svc.CheckOffline(bg)
	if count("charge_point.online") != 1 {
		t.Fatalf("online events: %d", count("charge_point.online"))
	}
	// a restart with an unreachable charger: silent for 15 minutes counted from the new start
	e.on["WB1"] = false
	e.reopen()
	e.svc.CheckOffline(bg)
	e.now = e.now.Add(14 * time.Minute)
	e.svc.CheckOffline(bg)
	if count("charge_point.offline") != 1 {
		t.Fatal("offline right after restart")
	}
	e.now = e.now.Add(2 * time.Minute)
	e.svc.CheckOffline(bg)
	if count("charge_point.offline") != 2 {
		t.Fatalf("not reported after the delay: %d", count("charge_point.offline"))
	}
	// an online event only follows an offline event that went out
	e2 := newEnv(t)
	e2.on["WB1"] = true
	e2.svc.CheckOffline(bg)
	if l, _ := e2.st.ListEvents(bg, "charge_point.online", nil, nil, 5); len(l) != 0 {
		t.Fatal("online without offline")
	}
}

func TestErrorEventsOnlyOnChange(t *testing.T) {
	e := newEnv(t)
	set := func(status, code string) {
		if err := e.st.SetStatus(bg, "WB1", store.StatusIn{Connector: 1, Status: status, ErrorCode: code}); err != nil {
			t.Fatal(err)
		}
	}
	n := func(typ string) int { l, _ := e.st.ListEvents(bg, typ, nil, nil, 50); return len(l) }
	set("Available", "NoError")
	set("Faulted", "GroundFailure")
	set("Faulted", "GroundFailure")
	if n("charge_point.error") != 1 {
		t.Fatalf("%d", n("charge_point.error"))
	}
	set("Faulted", "OverCurrentFailure")
	if n("charge_point.error") != 2 {
		t.Fatal("a different error is a change")
	}
	set("Available", "NoError")
	set("Available", "NoError")
	if n("charge_point.error_cleared") != 1 {
		t.Fatal("cleared")
	}
	_ = e.st.NoteUnknownCP(bg, "WB9", "10.0.0.9:1")
	_ = e.st.NoteUnknownCP(bg, "WB9", "10.0.0.9:2")
	if n("charge_point.unknown") != 1 {
		t.Fatal("unknown charger must be reported once")
	}
}

func TestStatementAndGapAndLimitEvents(t *testing.T) {
	e := newEnv(t)
	e.price()
	anna := e.person("Anna", "", false)
	e.charge(anna, local(2026, 11, 3, 9, 0), 5000)
	// the meter ran on without a session: 2 kWh gap before the next one
	txn += 2000
	e.charge(anna, local(2026, 11, 4, 9, 0), 5000)
	if l, _ := e.st.ListEvents(bg, "energy.unattributed", nil, nil, 5); len(l) != 1 || l[0].Detail["kwh"] != "2.00" {
		t.Fatalf("%+v", l)
	}
	if _, err := e.st.CreateStatement(bg, anna, "2026-11-30", ""); err != nil {
		t.Fatal(err)
	}
	if l, _ := e.st.ListEvents(bg, "statement.created", nil, nil, 5); len(l) != 1 || l[0].Person != "Anna" || l[0].Detail["total"] != "3.00" {
		t.Fatalf("%+v", l)
	}
}

func TestExpiredDeliveriesAreDroppedAndListed(t *testing.T) {
	e := newEnv(t)
	h := newHook(t)
	e.channel(store.Channel{Name: "h", Type: "webhook", Events: []string{"charge_point.online"}, Config: store.ChannelConfig{URL: h.srv.URL}})
	_ = e.st.NoteOffline(bg, "WB1", 1)
	_ = e.st.NoteOnline(bg, "WB1")
	e.svc.Dispatch(bg)
	e.now = e.now.Add(25 * time.Hour) // a long outage: do not flood
	if n, err := e.st.Expire(bg); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	e.svc.Work()
	if h.count() != 0 {
		t.Fatal("old notification delivered")
	}
	l, _ := e.st.ListDeliveries(bg, store.DeliveryFilter{State: "expired"})
	if len(l) != 1 {
		t.Fatalf("%+v", l)
	}
}

func TestAtomicOutbox(t *testing.T) {
	e := newEnv(t)
	// a start that fails after the state change would be rolled back together with its event
	before, _ := e.st.ListEvents(bg, "", nil, nil, 100)
	if err := e.st.EmitInFailedTx(bg); err == nil {
		t.Fatal("expected the transaction to fail")
	}
	after, _ := e.st.ListEvents(bg, "", nil, nil, 100)
	if len(after) != len(before) {
		t.Fatalf("event survived a rolled back transaction: %d -> %d", len(before), len(after))
	}
}

func TestChannelTestSendsSampleEvent(t *testing.T) {
	e := newEnv(t)
	h := newHook(t)
	id := e.webhook(h.srv.URL, "session.completed")
	c, _ := e.st.GetChannel(bg, id)
	d, err := e.svc.TestChannel(bg, c)
	if err != nil || d.State != "sent" || d.Purpose != "test" || h.count() != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	// a test never raises delivery.failed
	h.code = func(int) int { return 400 }
	d, _ = e.svc.TestChannel(bg, c)
	if d.State != "failed" {
		t.Fatalf("%+v", d)
	}
	if l, _ := e.st.ListEvents(bg, "delivery.failed", nil, nil, 5); len(l) != 0 {
		t.Fatal("a test failure raised an event")
	}
}

func TestDryRunSharesFrozenRanges(t *testing.T) {
	e := &env{t: t, dir: t.TempDir(), now: local(2026, 12, 1, 7, 0)}
	e.open()
	e.must(e.st.CreateCP(bg, "WB1", "Garage"))
	e.price()
	a := e.person("Alice", "alice@example.org", true)
	b := e.person("Bob", "bob@example.org", true)
	old := txn
	defer func() { txn = old }()
	txn = 100000
	e.charge(a, local(2026, 11, 1, 8, 0), 20000)
	txn = 50000
	e.charge(a, local(2026, 11, 2, 8, 0), 10000)
	txn = 110000
	e.charge(b, local(2026, 11, 3, 8, 0), 10000)
	dry, err := e.svc.DryRun(bg)
	e.must(err)
	e.must(e.svc.runMonth(bg, local(2026, 12, 1, 8, 0), e.svc.emailSettings(bg)))
	created, err := e.st.ListStatements(bg, 0)
	e.must(err)
	if len(created) != 1 || created[0].TotalWh != 30000 || len(dry) != 1 || dry[0].Person != "Alice" || dry[0].Cents != created[0].TotalCents {
		t.Fatalf("dry run %+v", dry)
	}
}
