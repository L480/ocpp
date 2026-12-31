package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/store"
)

// Service runs the delivery worker, the event dispatcher, the statement email scheduler and the offline monitor.
type Service struct {
	St     *store.Store
	SMTP   email.Config
	R      *email.Renderer
	HTTP   *http.Client
	Online func(cp string) bool
	Now    func() time.Time

	start    time.Time
	base     context.Context
	lastOn   map[string]time.Time
	mu       sync.Mutex
	previews map[string]preview
}

func New(st *store.Store, smtp email.Config, online func(string) bool) *Service {
	return &Service{St: st, SMTP: smtp, R: &email.Renderer{Loc: st.Loc, Currency: st.Currency}, Online: online, Now: st.Now,
		HTTP:   &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		lastOn: map[string]time.Time{}, previews: map[string]preview{}}
}

func (s *Service) logf(f string, a ...any) { log.Printf("notify: "+f, a...) }

// Run blocks until ctx ends; call RecoverAtStart first.
func (s *Service) Run(ctx context.Context, logDays int) {
	s.start = s.Now()
	s.mu.Lock()
	s.base = ctx
	s.mu.Unlock()
	if err := s.St.RecoverSending(ctx); err != nil {
		s.logf("recover: %v", err)
	}
	// anything that waited too long is dropped before the workers can pick it up
	if _, err := s.St.Expire(ctx); err != nil {
		s.logf("expire: %v", err)
	}
	tick := func(every time.Duration, f func()) {
		go func() {
			t := time.NewTicker(every)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					f()
				}
			}
		}()
	}
	tick(time.Second, func() { s.Dispatch(ctx); s.Work() })
	tick(20*time.Second, func() { s.RunDue(ctx) })
	tick(30*time.Second, func() { s.CheckOffline(ctx) })
	tick(time.Minute, func() {
		if _, err := s.St.Expire(ctx); err != nil {
			s.logf("expire: %v", err)
		}
	})
	tick(6*time.Hour, func() {
		if err := s.St.PruneNotify(ctx, s.Now().AddDate(0, 0, -logDays)); err != nil {
			s.logf("prune: %v", err)
		}
	})
	<-ctx.Done()
}

// Work sends every delivery that is due; it returns when the queue has nothing ready.
func (s *Service) Work() { s.work(0) }

// work runs on the service's own context: a browser that closes a request must not interrupt an email in flight.
func (s *Service) work(only int64) {
	s.mu.Lock()
	ctx := s.base
	s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
claim:
	for ctx.Err() == nil {
		d, err := s.St.Claim(ctx, only)
		if err != nil {
			s.logf("claim: %v", err)
			return
		}
		if d == nil {
			return
		}
		for d.Purpose == "statement" && d.Body == "" { // the payment state changed since it was queued: say what is true now
			if err := s.render(ctx, d); err != nil {
				_ = s.St.Finish(ctx, d.ID, store.Result{Outcome: "failed", Err: "The message does not render: " + err.Error()})
				continue claim
			} else if err := s.St.UpdateRendered(ctx, d); err != nil {
				_ = s.St.Finish(ctx, d.ID, store.Result{Outcome: "failed", Err: err.Error()})
				continue claim
			}
		}
		res := s.deliver(ctx, *d)
		if err := s.St.Finish(ctx, d.ID, res); err != nil {
			s.logf("finish %d: %v", d.ID, err)
			return
		}
		if only != 0 {
			return
		}
	}
}

var backoff = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour}

func (s *Service) retryAt(attempts int) time.Time {
	i := attempts - 1
	if i < 0 {
		i = 0
	}
	if i >= len(backoff) {
		i = len(backoff) - 1
	}
	return s.Now().Add(backoff[i])
}

func (s *Service) deliver(ctx context.Context, d store.Delivery) store.Result {
	if d.Type == "webhook" {
		if d.Body == "" {
			return store.Result{Outcome: "failed", Err: "the message was never rendered"}
		}
		return s.sendWebhook(ctx, d)
	}
	if strings.TrimSpace(d.Subject) == "" || strings.TrimSpace(d.Body) == "" {
		return store.Result{Outcome: "failed", Err: "the message was never rendered"} // never send an empty email
	}
	msg := email.Message{To: d.Recipient, BCC: d.BCC, Subject: d.Subject, HTML: d.Body, Text: email.PlainText(d.Body), ID: d.ExtID}
	if d.AttachPDF {
		b, name, err := s.pdfOf(ctx, d)
		if err != nil { // never send the statement without what was promised
			return store.Result{Outcome: "failed", Err: "The PDF could not be created: " + err.Error()}
		}
		msg.Attachments = []email.Attachment{{Name: name, Type: "application/pdf", Data: b}}
	}
	warn, err := s.SMTP.Send(ctx, msg)
	if err == nil {
		return store.Result{Outcome: "sent", Warning: warn}
	}
	if se, ok := err.(*email.SendError); ok && se.Unknown {
		return store.Result{Outcome: "unknown", Err: se.Msg + ": it may have been delivered, check before sending it again"}
	}
	if se, ok := err.(*email.SendError); ok && !se.Temporary {
		return store.Result{Outcome: "failed", Err: se.Msg}
	}
	return store.Result{Outcome: "retry", Err: err.Error(), Retry: s.retryAt(d.Attempts)}
}

// Dispatch fans recorded events out to the matching channels.
func (s *Service) Dispatch(ctx context.Context) {
	evs, err := s.St.OpenEvents(ctx, 50)
	if err != nil || len(evs) == 0 {
		if err != nil {
			s.logf("events: %v", err)
		}
		return
	}
	chs, err := s.St.ListChannels(ctx)
	if err != nil {
		s.logf("channels: %v", err)
		return
	}
	for _, r := range evs {
		var out []store.Delivery
		for _, c := range chs {
			if matches(c, r.Event) {
				out = append(out, s.deliveriesFor(c, r.Event, "event", "notification")...)
			}
		}
		if err := s.St.Dispatch(ctx, r.Seq, out); err != nil {
			s.logf("dispatch: %v", err)
			return
		}
	}
}

func matches(c store.Channel, e store.Event) bool {
	if !c.Enabled || !contains(c.Events, e.Type) {
		return false
	}
	if len(c.PersonIDs) > 0 && aboutPerson(e.Type) && !contains(c.PersonIDs, e.PersonID) {
		return false
	}
	if len(c.CPIDs) > 0 && !contains(c.CPIDs, e.ChargePoint) {
		return false
	}
	if e.Type == "delivery.failed" { // never through the channel that failed
		if id, ok := e.Detail["channel_id"].(float64); ok && int64(id) == c.ID {
			return false
		}
	}
	return true
}

// aboutPerson: only these events belong to one person; charger, card and email events go through regardless of the filter.
func aboutPerson(typ string) bool {
	return strings.HasPrefix(typ, "session.") || strings.HasPrefix(typ, "statement.") || typ == "limit.reached" || typ == "car.done"
}

func contains[T comparable](l []T, v T) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Service) emailSettings(ctx context.Context) EmailSettings {
	return LoadEmailSettings(ctx, s.St)
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func errf(f string, a ...any) error { return fmt.Errorf(f, a...) }

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
