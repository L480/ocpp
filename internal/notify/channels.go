package notify

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/store"
)

// deliveriesFor renders one event for one channel. Rendering problems become failed entries, never a lost event.
func (s *Service) deliveriesFor(c store.Channel, e store.Event, trigger, purpose string) []store.Delivery {
	cid := c.ID
	base := store.Delivery{Purpose: purpose, Type: c.Type, Trigger: trigger, ChannelID: &cid, ChannelName: c.Name, EventID: e.ID, EventType: e.Type}
	if purpose == "test" {
		base.ChannelID = &cid
	}
	ctx := email.EventContext(e)
	if c.Type == "webhook" {
		d := base
		d.ContentType = c.Config.ContentType
		if d.ContentType == "" {
			d.ContentType = "application/json"
		}
		body, err := s.webhookBody(c.Config, d.ContentType, e, ctx)
		if err != nil {
			d.State, d.LastError = "failed", err.Error()
		}
		d.Body = body
		return []store.Delivery{d}
	}
	subj, body, err := s.renderEmail(c.Config.Subject, c.Config.Body, email.DefaultEventSubject, email.DefaultEventBody, ctx)
	var out []store.Delivery
	for i, to := range c.Config.To {
		d := base
		d.Recipient, d.Subject, d.Body = to, subj, body
		if i == 0 {
			d.BCC = c.Config.BCC
		}
		if err != nil {
			d.State, d.LastError = "failed", err.Error()
		}
		out = append(out, d)
	}
	return out
}

func (s *Service) renderEmail(subject, body, defSubject, defBody string, data map[string]any) (string, string, error) {
	if strings.TrimSpace(subject) == "" {
		subject = defSubject
	}
	if strings.TrimSpace(body) == "" {
		body = defBody
	}
	subj, err := s.R.Render("subject.txt", subject, data)
	if err != nil {
		return "", "", errf("subject: %w", err)
	}
	subj = strings.Join(strings.Fields(strings.NewReplacer("\r", " ", "\n", " ").Replace(subj)), " ")
	if subj == "" {
		return "", "", errf("subject is empty")
	}
	html, err := s.R.Render("body.html", body, data)
	if err != nil {
		return "", "", errf("body: %w", err)
	}
	return subj, html, nil
}

func (s *Service) webhookBody(cfg store.ChannelConfig, contentType string, e store.Event, data map[string]any) (string, error) {
	if strings.TrimSpace(cfg.Body) == "" {
		b, _ := json.Marshal(e)
		return string(b), nil
	}
	name := "body.txt"
	isJSON := strings.Contains(strings.ToLower(contentType), "json")
	if isJSON {
		name = "body.json"
	}
	out, err := s.R.Render(name, cfg.Body, data)
	if err != nil {
		return "", err
	}
	if isJSON && !json.Valid([]byte(out)) {
		return "", errf("the template does not produce valid JSON")
	}
	return out, nil
}

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// ValidateChannel checks a channel and renders its templates against a sample of every event type.
func (s *Service) ValidateChannel(c *store.Channel) error {
	if c.Type != "email" && c.Type != "webhook" {
		return store.Bad("Type must be email or webhook")
	}
	if len(c.Events) == 0 {
		return store.Bad("Select at least one event")
	}
	for _, e := range c.Events {
		if !contains(store.EventTypes, e) {
			return store.Bad("Unknown event: %s", e)
		}
	}
	if c.Config.Subject != "" || c.Config.Body != "" || c.Type == "webhook" {
		// templates are checked below
	}
	cfg := &c.Config
	switch c.Type {
	case "email":
		to, err := CleanAddresses(cfg.To, "")
		if err != nil {
			return err
		}
		if len(to) == 0 {
			return store.Bad("Add at least one recipient")
		}
		bcc, err := CleanAddresses(cfg.BCC, "")
		if err != nil {
			return err
		}
		cfg.To, cfg.BCC = to, bcc
		for _, e := range email.SampleEvents(store.Currencies[0]) {
			if _, _, err := s.renderEmail(cfg.Subject, cfg.Body, email.DefaultEventSubject, email.DefaultEventBody, email.EventContext(e)); err != nil {
				return store.Bad("Template does not render for %s: %v", e.Type, err)
			}
		}
	case "webhook":
		u, err := url.Parse(strings.TrimSpace(cfg.URL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return store.Bad("The URL must start with http:// or https://")
		}
		cfg.URL = u.String()
		if cfg.ContentType == "" {
			cfg.ContentType = "application/json"
		}
		if strings.ContainsAny(cfg.ContentType, "\r\n") {
			return store.Bad("Invalid content type")
		}
		for k, v := range cfg.Headers {
			if !headerName.MatchString(k) || strings.ContainsAny(v, "\r\n") {
				return store.Bad("Invalid header %q", k)
			}
			switch strings.ToLower(k) {
			case "content-type", "content-length", "host", "x-plugkeeper-event", "x-plugkeeper-delivery", "x-plugkeeper-timestamp", "x-plugkeeper-signature":
				return store.Bad("The header %s is set by the backend", k)
			}
		}
		if len(cfg.Secret) > 200 || strings.ContainsAny(cfg.Secret, "\r\n") {
			return store.Bad("The signing secret is too long")
		}
		for _, e := range email.SampleEvents(store.Currencies[0]) {
			if _, err := s.webhookBody(*cfg, cfg.ContentType, e, email.EventContext(e)); err != nil {
				return store.Bad("Body template does not work for %s: %v", e.Type, err)
			}
		}
	}
	return nil
}

// View is the API shape of a channel: secrets are reported as set or not, never returned.
type View struct {
	store.Channel
	Config ViewConfig `json:"config"`
}

type ViewConfig struct {
	To          []string `json:"to,omitempty"`
	BCC         []string `json:"bcc,omitempty"`
	Subject     string   `json:"subject"`
	Body        string   `json:"body"`
	URL         string   `json:"url,omitempty"`
	ContentType string   `json:"content_type,omitempty"`
	HeaderNames []string `json:"header_names,omitempty"`
	SecretSet   bool     `json:"secret_set"`
}

func ViewOf(c store.Channel) View {
	v := View{Channel: c, Config: ViewConfig{To: c.Config.To, BCC: c.Config.BCC, Subject: c.Config.Subject, Body: c.Config.Body,
		URL: c.Config.URL, ContentType: c.Config.ContentType, SecretSet: c.Config.Secret != ""}}
	for k := range c.Config.Headers {
		v.Config.HeaderNames = append(v.Config.HeaderNames, k)
	}
	sortStrings(v.Config.HeaderNames)
	return v
}
