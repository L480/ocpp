package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/notify"
	"github.com/L480/plugkeeper/internal/store"
)

func (s *Server) svc() (*notify.Service, error) {
	if s.Notify == nil {
		return nil, store.Conflict("Notifications are not available")
	}
	return s.Notify, nil
}

func (s *Server) notifyRoutes(h func(method, path string, f handler), mux *http.ServeMux) {
	h("GET", "/email/settings", s.emailSettings)
	h("PUT", "/email/settings", s.putEmailSettings)
	h("GET", "/email/dry-run", s.emailDryRun)
	h("GET", "/email/template", s.emailTemplate)
	h("PUT", "/email/template", s.putEmailTemplate)
	h("POST", "/email/template/reset", s.resetEmailTemplate)
	h("POST", "/email/preview", s.emailPreview)
	h("POST", "/email/test", s.emailTest)
	h("GET", "/email/log", s.emailLog)
	h("POST", "/email/{id}/retry", s.deliveryAction("retry", true))
	h("POST", "/email/{id}/dismiss", s.deliveryAction("dismiss", true))
	h("POST", "/statements/{id}/email", s.emailStatement)
	h("GET", "/notifications/settings", s.notifySettings)
	h("PUT", "/notifications/settings", s.putNotifySettings)
	h("GET", "/notifications/channels", s.channels)
	h("POST", "/notifications/channels", s.createChannel)
	h("GET", "/notifications/channels/{id}", s.channel)
	h("PUT", "/notifications/channels/{id}", s.putChannel)
	h("DELETE", "/notifications/channels/{id}", s.deleteChannel)
	h("POST", "/notifications/channels/{id}/test", s.testChannel)
	h("GET", "/notifications/deliveries", s.deliveries)
	h("POST", "/notifications/deliveries/{id}/retry", s.deliveryAction("retry", false))
	h("POST", "/notifications/deliveries/{id}/dismiss", s.deliveryAction("dismiss", false))
	h("GET", "/events", s.events)
	// the HTML of a preview is served on its own with a locked-down policy
	mux.HandleFunc("GET /api/v1/email/preview/{token}", func(w http.ResponseWriter, r *http.Request) {
		if s.Notify == nil {
			writeErr(w, store.ErrNotFound)
			return
		}
		html, ok := s.Notify.PreviewHTML(r.PathValue("token"))
		if !ok {
			writeErr(w, store.ErrNotFound)
			return
		}
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data: https:; frame-ancestors 'self'")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><meta name="color-scheme" content="light dark">` + html))
	})
}

func (s *Server) emailSettings(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	m := notify.LoadEmailSettings(r.Context(), s.St)
	out := map[string]any{"smtp": n.SMTP.Public(), "bcc": m.BCC, "schedule": m.Schedule, "attach_pdf": m.AttachPDF, "last_run": m.LastRun}
	if m.Schedule.Enabled {
		out["next_run"] = m.Schedule.Next(s.St.Now(), s.St.Loc)
	}
	return out, nil
}

func (s *Server) putEmailSettings(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	var b struct {
		BCC       *[]string        `json:"bcc"`
		Schedule  *notify.Schedule `json:"schedule"`
		AttachPDF *bool            `json:"attach_pdf"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if err := n.SaveEmailSettings(r.Context(), b.BCC, b.Schedule, b.AttachPDF); err != nil {
		return nil, err
	}
	return s.emailSettings(r)
}

func (s *Server) emailDryRun(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	l, err := n.DryRun(r.Context())
	if err != nil {
		return nil, err
	}
	m := notify.LoadEmailSettings(r.Context(), s.St)
	return map[string]any{"run_at": m.Schedule.Next(s.St.Now(), s.St.Loc), "items": l}, nil
}

func (s *Server) emailTemplate(r *http.Request) (any, error) {
	m := notify.LoadEmailSettings(r.Context(), s.St)
	return map[string]any{"subject": m.Subject, "body": m.Body, "is_default": m.Subject == email.DefaultSubject && m.Body == email.DefaultBody,
		"default_subject": email.DefaultSubject, "default_body": email.DefaultBody}, nil
}

func (s *Server) putEmailTemplate(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	var b struct{ Subject, Body string }
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if err := n.SaveTemplate(r.Context(), b.Subject, b.Body); err != nil {
		return nil, err
	}
	return s.emailTemplate(r)
}

func (s *Server) resetEmailTemplate(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	if err := n.ResetTemplate(r.Context()); err != nil {
		return nil, err
	}
	return s.emailTemplate(r)
}

func (s *Server) emailPreview(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	var b struct {
		Scope       string `json:"scope"`
		Subject     string `json:"subject"`
		Body        string `json:"body"`
		StatementID int64  `json:"statement_id"`
		EventType   string `json:"event_type"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	return n.PreviewTemplate(r.Context(), b.Scope, b.Subject, b.Body, b.StatementID, b.EventType), nil
}

func (s *Server) emailTest(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	var b struct {
		To            string
		Subject, Body *string // absent: the saved text; present, even empty: what the preview shows
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	return n.SendTest(r.Context(), b.To, b.Subject, b.Body)
}

func (s *Server) emailLog(r *http.Request) (any, error) {
	l, err := s.St.ListDeliveries(r.Context(), store.DeliveryFilter{Scope: "email", Limit: 200})
	if err != nil {
		return nil, err
	}
	for i := range l {
		l[i].Body = ""
	}
	return l, nil
}

func (s *Server) emailStatement(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	d, err := n.EmailStatement(r.Context(), id)
	if err != nil {
		return nil, err
	}
	d.Body = ""
	return created{d}, nil
}

func (s *Server) deliveryAction(name string, emailOnly bool) handler {
	return func(r *http.Request) (any, error) {
		id, err := pathID(r)
		if err != nil {
			return nil, err
		}
		d, err := s.St.GetDelivery(r.Context(), id)
		if err != nil {
			return nil, err
		}
		if emailOnly != (d.Purpose == "statement" || d.Purpose == "test" && d.ChannelID == nil) {
			return nil, store.ErrNotFound
		}
		if name == "retry" {
			n, nerr := s.svc()
			if nerr != nil {
				return nil, nerr
			}
			err = n.RetryDelivery(r.Context(), id)
		} else {
			err = s.St.Dismiss(r.Context(), id)
		}
		if err != nil {
			return nil, err
		}
		d, err = s.St.GetDelivery(r.Context(), id)
		d.Body = ""
		return d, err
	}
}

func (s *Server) notifySettings(r *http.Request) (any, error) {
	return map[string]any{"offline_minutes": notify.OfflineMinutes(r.Context(), s.St), "event_types": store.EventTypes}, nil
}

func (s *Server) putNotifySettings(r *http.Request) (any, error) {
	var b struct {
		OfflineMinutes int `json:"offline_minutes"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if b.OfflineMinutes < 1 || b.OfflineMinutes > 1440 {
		return nil, store.Bad("Minutes must be between 1 and 1440")
	}
	if err := s.St.SetSettings(r.Context(), map[string]string{"notify.offline_minutes": strconv.Itoa(b.OfflineMinutes)}, "notifications"); err != nil {
		return nil, err
	}
	return s.notifySettings(r)
}

func (s *Server) channels(r *http.Request) (any, error) {
	l, err := s.St.ListChannels(r.Context())
	if err != nil {
		return nil, err
	}
	out := make([]notify.View, len(l))
	for i, c := range l {
		out[i] = notify.ViewOf(c)
	}
	return out, nil
}

func (s *Server) channel(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	c, err := s.St.GetChannel(r.Context(), id)
	return notify.ViewOf(c), err
}

type channelBody struct {
	Name    string          `json:"name"`
	Type    string          `json:"type"`
	Enabled *bool           `json:"enabled"`
	Events  []string        `json:"events"`
	Persons json.RawMessage `json:"persons"` // "all" or a non-empty list of person ids; absent keeps the stored filter
	CPIDs   *[]string       `json:"cp_ids"`  // absent keeps the stored filter
	Config  struct {
		To          []string           `json:"to"`
		BCC         []string           `json:"bcc"`
		Subject     string             `json:"subject"`
		Body        string             `json:"body"`
		URL         string             `json:"url"`
		ContentType string             `json:"content_type"`
		Headers     *map[string]string `json:"headers"` // absent keeps the stored ones
		Secret      *string            `json:"secret"`  // absent keeps, "" removes
	} `json:"config"`
}

// persons decides who a channel is for. An empty filter means everyone, so it is only ever stored on an explicit "all".
func (b channelBody) persons(c *store.Channel, isNew bool) error {
	if len(b.Persons) == 0 {
		if isNew {
			return store.Bad(`Say who the channel is for: "persons": "all" or a list of person ids`)
		}
		return nil
	}
	var all string
	var ids []int64
	switch {
	case json.Unmarshal(b.Persons, &all) == nil && all == "all":
		c.PersonIDs = []int64{}
	case json.Unmarshal(b.Persons, &ids) == nil && len(ids) > 0:
		c.PersonIDs = ids
	default:
		return store.Bad(`"persons" is "all" or a non-empty list of person ids`)
	}
	return nil
}

func (b channelBody) apply(c *store.Channel, isNew bool) error {
	c.Name = b.Name
	if b.Type != "" {
		c.Type = b.Type
	}
	c.Enabled = b.Enabled == nil || *b.Enabled
	c.Events = b.Events
	if b.CPIDs != nil {
		c.CPIDs = *b.CPIDs
	}
	if err := b.persons(c, isNew); err != nil {
		return err
	}
	cfg := &c.Config
	cfg.To, cfg.BCC, cfg.Subject, cfg.Body, cfg.URL, cfg.ContentType = b.Config.To, b.Config.BCC, b.Config.Subject, b.Config.Body, strings.TrimSpace(b.Config.URL), b.Config.ContentType
	if b.Config.Headers != nil {
		cfg.Headers = *b.Config.Headers
	}
	if b.Config.Secret != nil {
		cfg.Secret = *b.Config.Secret
	}
	return nil
}

func (s *Server) saveChannel(r *http.Request, c store.Channel) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	var b channelBody
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if err := b.apply(&c, c.ID == 0); err != nil {
		return nil, err
	}
	if err := n.ValidateChannel(&c); err != nil {
		return nil, err
	}
	id, err := s.St.SaveChannel(r.Context(), c)
	if err != nil {
		return nil, err
	}
	out, err := s.St.GetChannel(r.Context(), id)
	return notify.ViewOf(out), err
}

func (s *Server) createChannel(r *http.Request) (any, error) {
	v, err := s.saveChannel(r, store.Channel{})
	if err != nil {
		return nil, err
	}
	return created{v}, nil
}

func (s *Server) putChannel(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	c, err := s.St.GetChannel(r.Context(), id)
	if err != nil {
		return nil, err
	}
	return s.saveChannel(r, c)
}

func (s *Server) deleteChannel(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, s.St.DeleteChannel(r.Context(), id)
}

func (s *Server) testChannel(r *http.Request) (any, error) {
	n, err := s.svc()
	if err != nil {
		return nil, err
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	c, err := s.St.GetChannel(r.Context(), id)
	if err != nil {
		return nil, err
	}
	d, err := n.TestChannel(r.Context(), c)
	d.Body = ""
	return d, err
}

func (s *Server) deliveries(r *http.Request) (any, error) {
	q := r.URL.Query()
	ch, err := qInt(q.Get("channel"), 0)
	if err != nil {
		return nil, err
	}
	lim, err := qInt(q.Get("limit"), 100)
	if err != nil {
		return nil, err
	}
	l, err := s.St.ListDeliveries(r.Context(), store.DeliveryFilter{Scope: "notify", ChannelID: int64(ch), State: q.Get("state"), Limit: lim})
	if err != nil {
		return nil, err
	}
	for i := range l {
		l[i].Body = ""
	}
	return l, nil
}

func (s *Server) events(r *http.Request) (any, error) {
	q := r.URL.Query()
	var from, to *time.Time
	if v := q.Get("from"); v != "" {
		t, err := store.ParseWhen(v, s.St.Loc, false)
		if err != nil {
			return nil, err
		}
		from = &t
	}
	if v := q.Get("to"); v != "" {
		t, err := store.ParseWhen(v, s.St.Loc, true)
		if err != nil {
			return nil, err
		}
		t = t.Add(time.Second)
		to = &t
	}
	lim, err := qInt(q.Get("limit"), 100)
	if err != nil {
		return nil, err
	}
	return s.St.ListEvents(r.Context(), q.Get("type"), from, to, lim)
}
