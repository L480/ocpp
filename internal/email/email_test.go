package email

import (
	"context"
	"github.com/L480/plugkeeper/internal/store"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/smtptest"
)

var berlin, _ = time.LoadLocation("Europe/Berlin")

func rend() *Renderer { return &Renderer{Loc: berlin} }

func TestRenderEscapesHTMLAndStrictUndefined(t *testing.T) {
	out, err := rend().Render("body.html", "<p>{{ name }}</p>", map[string]any{"name": `<script>alert(1)</script>`})
	if err != nil || strings.Contains(out, "<script>") || !strings.Contains(out, "&lt;script&gt;") {
		t.Fatalf("%q %v", out, err)
	}
	_, err = rend().Render("body.html", "line1\nline2 {{ nope }}", map[string]any{})
	re, ok := err.(*RenderError)
	if !ok || re.Line != 2 {
		t.Fatalf("want line 2, got %#v", err)
	}
	if _, err := rend().Render("body.html", "{% if %}", nil); err == nil {
		t.Fatal("syntax error accepted")
	}
}

func TestRenderLimits(t *testing.T) {
	start := time.Now()
	if _, err := rend().Render("body.html", "{% for i in range(100000000) %}x{% endfor %}", nil); err == nil {
		t.Fatal("huge range accepted")
	}
	_, err := rend().Render("body.html", "{% for i in range(9000) %}{% for j in range(9000) %}x{% endfor %}{% endfor %}", nil)
	if err == nil || !strings.Contains(err.Error(), "endless") || time.Since(start) > 5*time.Second {
		t.Fatalf("loop not stopped: %v after %v", err, time.Since(start))
	}
	if _, err := rend().Render("body.html", `{% include "x" %}`, nil); err == nil {
		t.Fatal("include worked without a loader")
	}
	if _, err := rend().Render("body.html", `{% extends "x" %}`, nil); err == nil {
		t.Fatal("extends worked without a loader")
	}
}

func TestFilters(t *testing.T) {
	out, err := rend().Render("x.txt", `{{ 633|money }}|{{ -5|money }}|{{ 18.42|kwh }}|{{ 0.005|kwh }}|{{ t|date }}|{{ t|datetime }}`, map[string]any{"t": "2026-12-27T23:30:00Z"})
	if err != nil || out != "6.33 €|-0.05 €|18.42 kWh|0.01 kWh|2026-12-28|2026-12-28 00:30" {
		t.Fatalf("%q %v", out, err)
	}
	chf := &Renderer{Loc: berlin, Currency: func(context.Context) store.Currency { return store.Currencies[1] }}
	if out, err := chf.Render("x.txt", `{{ 633|money }}|{{ currency.code }}|{{ currency.unit }}`, nil); err != nil || out != "6.33 CHF|CHF|Rp./kWh" {
		t.Fatalf("%q %v", out, err)
	}
	j, err := rend().Render("body.json", `{"summary": {{ s }}, "n": {{ n }}}`, map[string]any{"s": `quote " and <b>`, "n": 3})
	if err != nil || !strings.Contains(j, `"quote \" and \u003cb\u003e"`) && !strings.Contains(j, `"quote \" and <b>"`) {
		t.Fatalf("%q %v", j, err)
	}
}

func TestDefaultStatementTemplate(t *testing.T) {
	st, email := SampleStatement(berlin)
	st.PersonName = `Anna <b>&"`
	data := StatementContext(st, email, berlin, 2)
	html, err := rend().Render("body.html", DefaultBody, data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html, "<b>&") || !strings.Contains(html, "Anna &lt;b&gt;") {
		t.Fatalf("name not escaped: %s", html)
	}
	if strings.Contains(html, "<img") || strings.Contains(html, "<script") {
		t.Fatal("images or scripts in the default")
	}
	text := PlainText(html)
	for _, want := range []string{"November 2026", "16.54 €", "2026-11-03 | 17:40 – 19:40 | Blue fob | 18.42 kWh | 34.36 | 6.33 €", "2026-11-12 | 22:40 – 2026-11-13 06:12 | Blue fob", "Total | | | 49.57 kWh"} {
		if !strings.Contains(text, want) {
			t.Errorf("plain text lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "2 earlier sessions up to 2026-11-30") {
		t.Errorf("skipped note missing:\n%s", text)
	}
	none, _ := rend().Render("body.html", DefaultBody, StatementContext(st, email, berlin, 0))
	if strings.Contains(none, "not included yet") {
		t.Error("skipped note shown for 0")
	}
	subj, err := rend().Render("subject.txt", DefaultSubject, data)
	if err != nil || subj != "Your charging statement for November 2026" {
		t.Fatalf("%q %v", subj, err)
	}
}

func TestEveryEventRendersWithDefaults(t *testing.T) {
	for _, e := range SampleEvents(store.Currencies[0]) {
		if _, err := rend().Render("subject.txt", DefaultEventSubject, EventContext(e)); err != nil {
			t.Errorf("%s subject: %v", e.Type, err)
		}
		if _, err := rend().Render("body.html", DefaultEventBody, EventContext(e)); err != nil {
			t.Errorf("%s body: %v", e.Type, err)
		}
	}
}

func cfgFor(s *smtptest.Server, security string) Config {
	h, p, _ := net.SplitHostPort(s.Addr)
	port, _ := strconv.Atoi(p)
	c, _ := FromEnv(func(k string) string {
		return map[string]string{"SMTP_HOST": h, "SMTP_PORT": strconv.Itoa(port), "SMTP_FROM": "Plugkeeper <noreply@example.org>", "SMTP_SECURITY": security}[k]
	})
	c.RootCAs = s.CertPool
	c.Host = "localhost"
	c.Timeout = 5 * time.Second
	return c
}

var msg = Message{To: "anna@example.org", Subject: "Hello ü", HTML: "<p>Hi <b>there</b></p>", Text: "Hi there"}

func TestSendModes(t *testing.T) {
	for _, mode := range []string{"starttls", "tls", "none"} {
		s, err := smtptest.Start(mode)
		if err != nil {
			t.Fatal(err)
		}
		c := cfgFor(s, mode)
		if mode != "none" {
			s.Configure(func(s *smtptest.Server) { s.User, s.Pass = "user", "pw" })
			c.Username, c.Password = "user", "pw"
		}
		m := msg
		m.BCC = []string{"audit@example.org"}
		if _, err := c.Send(context.Background(), m); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		got := s.Messages()
		if len(got) != 1 || got[0].From != "noreply@example.org" || strings.Join(got[0].Rcpt, ",") != "anna@example.org,audit@example.org" {
			t.Fatalf("%s envelope: %+v", mode, got)
		}
		d := got[0].Data
		if strings.Contains(strings.ToLower(d), "\nbcc:") || strings.Contains(d, "audit@example.org") {
			t.Fatalf("%s: BCC leaked into the message:\n%s", mode, d)
		}
		for _, want := range []string{"To: <anna@example.org>", "Subject: =?utf-8?q?Hello_=C3=BC?=", "Date: ", "Message-ID: <", "multipart/alternative", "text/plain; charset=utf-8", "text/html; charset=utf-8"} {
			if !strings.Contains(d, want) {
				t.Errorf("%s: missing %q in\n%s", mode, want, d)
			}
		}
		s.Close()
	}
}

func TestSendSecurityRules(t *testing.T) {
	// no STARTTLS offered: refuse instead of falling back to plain text
	s, _ := smtptest.Start("starttls")
	s.Configure(func(s *smtptest.Server) { s.NoTLS = true })
	_, err := cfgFor(s, "starttls").Send(context.Background(), msg)
	if se, ok := err.(*SendError); !ok || se.Temporary || len(s.Messages()) != 0 {
		t.Fatalf("starttls downgrade: %v", err)
	}
	// an untrusted certificate is refused
	s2, _ := smtptest.Start("starttls")
	c := cfgFor(s2, "starttls")
	c.RootCAs = nil
	if _, err := c.Send(context.Background(), msg); err == nil || len(s2.Messages()) != 0 {
		t.Fatalf("untrusted certificate accepted: %v", err)
	}
	// no password over an unencrypted connection
	s3, _ := smtptest.Start("none")
	c3 := cfgFor(s3, "none")
	c3.Username, c3.Password = "u", "p"
	if _, err := c3.Send(context.Background(), msg); err == nil || len(s3.Messages()) != 0 {
		t.Fatalf("password sent in clear: %v", err)
	}
	// wrong password is permanent
	s4, _ := smtptest.Start("starttls")
	s4.Configure(func(s *smtptest.Server) { s.User, s.Pass = "u", "right" })
	c4 := cfgFor(s4, "starttls")
	c4.Username, c4.Password = "u", "wrong"
	if _, err := c4.Send(context.Background(), msg); err == nil || err.(*SendError).Temporary {
		t.Fatalf("bad login: %v", err)
	}
}

func TestSendErrorsAndRefusedRecipients(t *testing.T) {
	s, _ := smtptest.Start("none")
	c := cfgFor(s, "none")
	s.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "451 try later" } })
	if _, err := c.Send(context.Background(), msg); err == nil || !err.(*SendError).Temporary {
		t.Fatalf("4xx must be temporary: %v", err)
	}
	s.Configure(func(s *smtptest.Server) { s.OnData = func() string { return "554 rejected" } })
	if _, err := c.Send(context.Background(), msg); err == nil || err.(*SendError).Temporary {
		t.Fatalf("5xx must be permanent: %v", err)
	}
	s.Configure(func(s *smtptest.Server) { s.OnData = nil })
	before := s.DataCommands()
	s.Configure(func(s *smtptest.Server) {
		s.OnRcpt = func(a string) string {
			if a == "anna@example.org" {
				return "550 no such user"
			}
			return ""
		}
	})
	if _, err := c.Send(context.Background(), Message{To: "anna@example.org", BCC: []string{"audit@example.org"}, Subject: "x", HTML: "x", Text: "x"}); err == nil || s.DataCommands() != before {
		t.Fatalf("refused main recipient must stop before DATA: %v", err)
	}
	s.Configure(func(s *smtptest.Server) {
		s.OnRcpt = func(a string) string {
			if a == "audit@example.org" {
				return "550 no such user"
			}
			return ""
		}
	})
	m := msg
	m.BCC = []string{"audit@example.org", "ok@example.org"}
	w, err := c.Send(context.Background(), m)
	if err != nil || !strings.Contains(w, "audit@example.org") || strings.Contains(w, "ok@example.org") {
		t.Fatalf("refused BCC must only warn: %q %v", w, err)
	}
	if got := s.Messages(); len(got) != 1 || strings.Join(got[0].Rcpt, ",") != "anna@example.org,ok@example.org" {
		t.Fatalf("%+v", got)
	}
}

func TestHeaderInjection(t *testing.T) {
	c := cfgFor(&smtptest.Server{Addr: "127.0.0.1:1"}, "none")
	raw, err := c.Build(Message{To: "anna@example.org", Subject: "Hi\r\nBcc: evil@example.org\nX: y", HTML: "<p>x</p>", Text: "x"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	head := string(raw[:strings.Index(string(raw), "\r\n\r\n")])
	if strings.Contains(strings.ToLower(head), "\r\nbcc:") || strings.Count(head, "\r\nSubject:") != 1 {
		t.Fatalf("injection worked:\n%s", head)
	}
	if _, err := c.Build(Message{To: "anna@example.org\r\nBcc: evil@example.org", Subject: "x"}, time.Now()); err == nil {
		t.Fatal("recipient with CRLF accepted")
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c, err := FromEnv(env(map[string]string{}))
	if err != nil || c.Enabled() || c.Port != 587 || c.Security != "starttls" {
		t.Fatalf("%+v %v", c, err)
	}
	if got := strings.Join(c.Missing(), ","); got != "SMTP_HOST,SMTP_FROM" {
		t.Fatal(got)
	}
	c, err = FromEnv(env(map[string]string{"SMTP_HOST": "mail.example.org", "SMTP_FROM": "noreply@example.org", "SMTP_SECURITY": "TLS", "SMTP_USERNAME": "u", "SMTP_PASSWORD": "hunter2"}))
	if err != nil || !c.Enabled() || c.Port != 465 {
		t.Fatalf("%+v %v", c, err)
	}
	pub := c.Public()
	for _, v := range pub {
		if s, ok := v.(string); ok && (strings.Contains(s, "hunter2") || s == "u") {
			t.Fatalf("secret in public view: %v", pub)
		}
	}
	for _, bad := range []map[string]string{{"SMTP_SECURITY": "ssl"}, {"SMTP_PORT": "x"}, {"SMTP_FROM": "not an address"}} {
		if _, err := FromEnv(env(bad)); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

// P3-4: every event type has a sample, so a template preview never falls back to another event
func TestSampleEventsCoverAllTypes(t *testing.T) {
	var got []string
	for _, e := range SampleEvents(store.Currencies[0]) {
		got = append(got, e.Type)
	}
	if len(got) != len(store.EventTypes) {
		t.Fatalf("%v vs %v", got, store.EventTypes)
	}
	seen := map[string]bool{}
	for _, g := range got {
		seen[g] = true
	}
	for _, want := range store.EventTypes {
		if !seen[want] {
			t.Errorf("no sample for %s", want)
		}
	}
}
