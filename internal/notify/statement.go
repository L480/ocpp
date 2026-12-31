package notify

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/payment"
	"github.com/L480/plugkeeper/internal/store"
)

// DryRunItem tells what the next scheduled run would do right now.
type DryRunItem struct {
	Person   string `json:"person"`
	Email    string `json:"email"`
	Sessions int    `json:"sessions"`
	Cents    int64  `json:"amount_cents"`
}

func (s *Service) DryRun(ctx context.Context) ([]DryRunItem, error) {
	period, end := BilledMonth(s.Schedule(ctx).Next(s.Now(), s.St.Loc), s.St.Loc)
	rcpt, err := s.St.EmailRecipients(ctx, period)
	if err != nil {
		return nil, err
	}
	people := make([]int64, len(rcpt))
	for i, r := range rcpt {
		people[i] = r.PersonID
	}
	previews, err := s.St.PreviewStatements(ctx, people, end)
	if err != nil {
		return nil, err
	}
	out := []DryRunItem{}
	for i, r := range rcpt {
		p := previews[i]
		if len(p.Items) > 0 {
			out = append(out, DryRunItem{r.Name, r.Email, len(p.Items), p.TotalCents})
		}
	}
	return out, nil
}

func (s *Service) Schedule(ctx context.Context) Schedule { return s.emailSettings(ctx).Schedule }

// SaveSchedule stores the schedule. Turning it on or moving it never runs a past month: the latest
// run time that has already passed counts as done. Saving it unchanged keeps a missed run due.
func (s *Service) SaveSchedule(ctx context.Context, sc Schedule) error {
	return s.SaveEmailSettings(ctx, EmailPatch{Schedule: &sc})
}

// EmailPatch holds the settings to change; nil leaves one as it is.
type EmailPatch struct {
	BCC       *[]string `json:"bcc"`
	Schedule  *Schedule `json:"schedule"`
	AttachPDF *bool     `json:"attach_pdf"`
	PaymentQR *bool     `json:"payment_qr"`
}

// SaveEmailSettings validates everything first and stores it in one transaction: a rejected part
// leaves the other unsaved too.
func (s *Service) SaveEmailSettings(ctx context.Context, p EmailPatch) error {
	kv, bcc, sc := map[string]string{}, p.BCC, p.Schedule
	if bcc != nil {
		l, err := CleanAddresses(*bcc, "")
		if err != nil {
			return err
		}
		kv["email.bcc"] = asJSON(l)
	}
	if p.AttachPDF != nil {
		kv["email.attach_pdf"] = fmt.Sprint(*p.AttachPDF)
	}
	if p.PaymentQR != nil {
		kv["email.payment_qr"] = fmt.Sprint(*p.PaymentQR)
	}
	if sc != nil {
		if err := sc.Validate(); err != nil {
			return store.Bad("%v", err)
		}
		kv["email.schedule"] = asJSON(*sc)
		old := s.Schedule(ctx)
		if sc.Enabled && !(old.Enabled && old.Day == sc.Day && old.Time == sc.Time) {
			kv["email.last_run"] = RunKey(sc.Latest(s.Now(), s.St.Loc), s.St.Loc)
		}
	}
	if len(kv) == 0 {
		return nil
	}
	return s.St.SetSettings(ctx, kv, "email-settings")
}

// RunDue runs the latest scheduled run if it has not happened yet (also catching up after downtime).
func (s *Service) RunDue(ctx context.Context) {
	if !s.SMTP.Enabled() {
		return
	}
	m := s.emailSettings(ctx)
	if !m.Schedule.Enabled {
		return
	}
	at := m.Schedule.Latest(s.Now(), s.St.Loc)
	key := RunKey(at, s.St.Loc)
	if key <= m.LastRun {
		return
	}
	if err := s.runMonth(ctx, at, m); err != nil {
		s.logf("scheduled run: %v", err)
		return
	}
	_ = s.St.SetSettings(ctx, map[string]string{"email.last_run": key}, "")
}

// runMonth bills the previous month for everyone who wants the email; each person is one transaction,
// so a crash in between is repaired by running again.
func (s *Service) runMonth(ctx context.Context, at time.Time, m EmailSettings) error {
	period, end := BilledMonth(at, s.St.Loc)
	rcpt, err := s.St.EmailRecipients(ctx, period)
	if err != nil {
		return err
	}
	for _, r := range rcpt {
		p, err := s.St.PreviewStatement(ctx, r.PersonID, end)
		if err != nil {
			return err
		}
		if len(p.Items) == 0 {
			continue
		}
		pid := r.PersonID
		_, err = s.St.CreateStatementWith(ctx, r.PersonID, end, "", func(tx *sql.Tx, st store.Statement) error {
			d := s.statementDelivery(ctx, m, st, r.Email, "scheduled")
			d.PersonID, d.Period = &pid, period
			_, err := s.St.InsertDelivery(ctx, tx, d)
			return err
		})
		if err != nil {
			return fmt.Errorf("%s: %w", r.Name, err)
		}
	}
	return nil
}

var rePayment = regexp.MustCompile(`\{[{%][^}%]*\bpayment\b`)

// statementEmail renders subject and body of a statement email. The payment code goes below the text unless the text places it itself.
func (s *Service) statementEmail(ctx context.Context, m EmailSettings, st store.Statement, to string, skipped int) (string, string, error) {
	data, body := email.StatementContext(st, to, s.St.Loc, skipped), m.Body
	if strings.TrimSpace(body) == "" {
		body = email.DefaultBody
	}
	if m.PaymentQR {
		if p := s.PayBlock(ctx, st); p != nil {
			img, err := payment.PNG(p.Matrix)
			if err != nil {
				return "", "", err
			}
			data["payment"] = email.PaymentContext(p.Holder, p.IBAN, p.Reference, img)
			if !rePayment.MatchString(body) {
				body += email.PaymentBlock
			}
		}
	}
	return s.renderEmail(m.Subject, body, email.DefaultSubject, email.DefaultBody, data)
}

func (s *Service) statementDelivery(ctx context.Context, m EmailSettings, st store.Statement, to, trigger string) store.Delivery {
	sid, pid := st.ID, st.PersonID
	d := store.Delivery{RenderedPaid: st.Status == "paid", Purpose: "statement", Type: "email", Trigger: trigger, StatementID: &sid, PersonID: &pid, Recipient: to, AttachPDF: m.AttachPDF}
	bcc, _ := CleanAddresses(m.BCC, to)
	d.BCC = bcc
	subj, body, err := s.statementEmail(ctx, m, st, to, st.Skipped)
	d.Subject, d.Body = subj, body
	if err != nil {
		d.State, d.LastError = "failed", err.Error()
	}
	return d
}

// EmailStatement queues the email of an existing statement.
func (s *Service) EmailStatement(ctx context.Context, id int64) (store.Delivery, error) {
	if !s.SMTP.Enabled() {
		return store.Delivery{}, store.Conflict("Email is not configured (set SMTP_HOST and SMTP_FROM)")
	}
	st, err := s.St.GetStatement(ctx, id)
	if err != nil {
		return store.Delivery{}, err
	}
	if st.Status == "cancelled" {
		return store.Delivery{}, store.Conflict("A cancelled statement cannot be emailed")
	}
	_, addr, err := s.St.PersonEmail(ctx, st.PersonID)
	if err != nil {
		return store.Delivery{}, err
	}
	if addr == "" {
		return store.Delivery{}, store.Bad("%s has no email address", st.PersonName)
	}
	if p, err := s.St.PreviewStatement(ctx, st.PersonID, st.PeriodEnd); err == nil {
		st.Skipped = p.ExcludedReview + p.ExcludedNoPrice
	}
	d := s.statementDelivery(ctx, s.emailSettings(ctx), st, addr, "manual")
	if d.State == "failed" {
		return store.Delivery{}, store.Bad("The email template does not render: %s", d.LastError)
	}
	did, err := s.St.QueueDelivery(ctx, d)
	if err != nil {
		return store.Delivery{}, err
	}
	return s.St.GetDelivery(ctx, did)
}

// SendTest renders the sample statement with the given (or saved) templates and sends it to one address.
func (s *Service) SendTest(ctx context.Context, to string, subject, body *string) (store.Delivery, error) {
	if !s.SMTP.Enabled() {
		return store.Delivery{}, store.Conflict("Email is not configured (set SMTP_HOST and SMTP_FROM)")
	}
	addrs, err := CleanAddresses([]string{to}, "")
	if err != nil || len(addrs) != 1 {
		return store.Delivery{}, store.Bad("Enter one valid email address")
	}
	m := s.emailSettings(ctx)
	if subject != nil {
		m.Subject = *subject
	}
	if body != nil {
		m.Body = *body
	}
	st, addr := email.SampleStatement(s.St.Loc)
	subj, html, err := s.statementEmail(ctx, m, st, addr, 1)
	if err != nil {
		return store.Delivery{}, store.Bad("%v", err)
	}
	id, err := s.St.QueueDelivery(ctx, store.Delivery{Purpose: "test", Type: "email", Trigger: "test", Recipient: addrs[0], Subject: "[Test] " + subj, Body: html, AttachPDF: m.AttachPDF})
	if err != nil {
		return store.Delivery{}, err
	}
	return s.waitDone(ctx, id)
}

// waitDone sends one delivery right away and waits for its result; it touches nothing else in the queue.
func (s *Service) waitDone(ctx context.Context, id int64) (store.Delivery, error) {
	s.work(id)
	deadline := time.Now().Add(20 * time.Second)
	for {
		d, err := s.St.GetDelivery(ctx, id)
		if err != nil || (d.State != "pending" && d.State != "sending") || time.Now().After(deadline) || ctx.Err() != nil {
			return d, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// SaveTemplate stores the statement email templates after checking that they render.
func (s *Service) SaveTemplate(ctx context.Context, subject, body string) error {
	st, addr := email.SampleStatement(s.St.Loc)
	for _, skipped := range []int{0, 2} {
		data := email.StatementContext(st, addr, s.St.Loc, skipped)
		if skipped > 0 { // both kinds of text have to work: with and without the payment code
			data["payment"] = email.PaymentContext("Anna", "DE89 3704 0044 0532 0130 00", "Statement "+st.Number, nil)
		}
		if _, _, err := s.renderEmail(subject, body, email.DefaultSubject, email.DefaultBody, data); err != nil {
			return store.Bad("%v", err)
		}
	}
	return s.St.SetSettings(ctx, map[string]string{"email.subject": subject, "email.body": body}, "email-template")
}

func (s *Service) ResetTemplate(ctx context.Context) error {
	return s.St.DeleteSettings(ctx, "email-template", "email.subject", "email.body")
}

// TestChannel sends a sample event through one channel.
func (s *Service) TestChannel(ctx context.Context, c store.Channel) (store.Delivery, error) {
	if c.Type == "email" && !s.SMTP.Enabled() {
		return store.Delivery{}, store.Conflict("Email is not configured (set SMTP_HOST and SMTP_FROM)")
	}
	ev := email.SampleEvents(s.St.Currency(ctx))[1]
	ev.Summary = "Test: " + ev.Summary
	ds := s.deliveriesFor(c, ev, "test", "test")
	if len(ds) == 0 {
		return store.Delivery{}, store.Bad("The channel has no recipient")
	}
	for _, d := range ds {
		if d.State == "failed" {
			return store.Delivery{}, store.Bad("%s", d.LastError)
		}
	}
	list, err := s.St.QueueDeliveries(ctx, ds...)
	if err != nil {
		return store.Delivery{}, err
	}
	// one answer for all recipients: the first that did not go out, else the first
	var out store.Delivery
	var errs []string
	for _, id := range list {
		d, err := s.waitDone(ctx, id)
		if err != nil {
			return d, err
		}
		if d.State != "sent" {
			errs = append(errs, d.Recipient+": "+d.LastError)
		}
		if out.ID == 0 || out.State == "sent" && d.State != "sent" {
			out = d
		}
	}
	if len(list) > 1 && len(errs) > 0 {
		out.LastError = strings.Join(errs, "; ")
	}
	return out, nil
}

// CheckOffline emits charge_point.offline after the configured minutes without a connection, counted from
// the last time we saw it online or from process start, whichever is later.
func (s *Service) CheckOffline(ctx context.Context) {
	now := s.Now()
	if s.start.IsZero() {
		s.start = now
	}
	cps, err := s.St.ListCPs(ctx)
	if err != nil {
		return
	}
	notified, err := s.St.OfflineNotified(ctx)
	if err != nil {
		return
	}
	mins := OfflineMinutes(ctx, s.St)
	for _, cp := range cps {
		if s.Online != nil && s.Online(cp.ID) {
			s.lastOn[cp.ID] = now
			if notified[cp.ID] {
				if err := s.St.NoteOnline(ctx, cp.ID); err != nil {
					s.logf("online: %v", err)
				}
			}
			continue
		}
		since := s.start
		if t, ok := s.lastOn[cp.ID]; ok && t.After(since) {
			since = t
		}
		if !notified[cp.ID] && now.Sub(since) >= time.Duration(mins)*time.Minute {
			if err := s.St.NoteOffline(ctx, cp.ID, mins); err != nil {
				s.logf("offline: %v", err)
			}
		}
	}
}

// Metrics is what the metrics endpoint needs.
type Metrics struct {
	Stats      store.Stats
	Configured bool
	NextRun    *time.Time
	LastDue    *time.Time // latest run time that has passed
	LastDone   bool       // that run has happened
}

func (s *Service) Metrics(ctx context.Context) (Metrics, error) {
	st, err := s.St.Stats(ctx)
	if err != nil {
		return Metrics{}, err
	}
	m := Metrics{Stats: st, Configured: s.SMTP.Enabled()}
	if sc := s.Schedule(ctx); sc.Enabled {
		t := sc.Next(s.Now(), s.St.Loc)
		m.NextRun = &t
		due := sc.Latest(s.Now(), s.St.Loc)
		m.LastDue, m.LastDone = &due, RunKey(due, s.St.Loc) <= s.emailSettings(ctx).LastRun
	}
	return m, nil
}
