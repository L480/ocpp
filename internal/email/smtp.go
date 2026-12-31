package email

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Config comes from the environment only; the password is never exposed or logged.
type Config struct {
	Host, Username, Password, Security string
	Port                               int
	From                               *mail.Address
	Timeout                            time.Duration
	RootCAs                            *x509.CertPool // tests only; nil uses the system roots
}

// FromEnv reads SMTP_*; no SMTP_HOST means the feature is off.
func FromEnv(get func(string) string) (Config, error) {
	c := Config{Host: strings.TrimSpace(get("SMTP_HOST")), Username: get("SMTP_USERNAME"), Password: get("SMTP_PASSWORD"),
		Security: strings.ToLower(strings.TrimSpace(get("SMTP_SECURITY"))), Port: 587, Timeout: 30 * time.Second}
	if c.Security == "" {
		c.Security = "starttls"
	}
	if c.Security != "starttls" && c.Security != "tls" && c.Security != "none" {
		return c, errors.New("SMTP_SECURITY must be starttls, tls or none")
	}
	if v := get("SMTP_PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			return c, errors.New("SMTP_PORT is not a valid port")
		}
		c.Port = p
	} else if c.Security == "tls" {
		c.Port = 465
	} else if c.Security == "none" {
		c.Port = 25
	}
	if v := strings.TrimSpace(get("SMTP_FROM")); v != "" {
		a, err := mail.ParseAddress(v)
		if err != nil {
			return c, errors.New("SMTP_FROM is not a valid address")
		}
		c.From = a
	}
	return c, nil
}

func (c Config) Enabled() bool { return c.Host != "" && c.From != nil }

// Missing names the variables that keep the feature off.
func (c Config) Missing() []string {
	var m []string
	if c.Host == "" {
		m = append(m, "SMTP_HOST")
	}
	if c.From == nil {
		m = append(m, "SMTP_FROM")
	}
	return m
}

// Public is what the API may show: no user name, no password.
func (c Config) Public() map[string]any {
	from := ""
	if c.From != nil {
		from = c.From.String()
	}
	return map[string]any{"configured": c.Enabled(), "missing": nonNil(c.Missing()), "host": c.Host, "port": c.Port, "from": from, "security": c.Security}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// SendError says whether trying again can help.
type SendError struct {
	Temporary bool
	Unknown   bool // the message was sent completely but the final answer never came: it may have been delivered
	Msg       string
}

func (e *SendError) Error() string { return e.Msg }

func classify(err error, stage string) error {
	var te *textproto.Error
	if errors.As(err, &te) {
		return &SendError{Temporary: te.Code >= 400 && te.Code < 500, Msg: fmt.Sprintf("%s: %d %s", stage, te.Code, te.Msg)}
	}
	var ne net.Error
	if errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
		return &SendError{Temporary: true, Msg: stage + ": network error"}
	}
	return &SendError{Temporary: true, Msg: stage + ": " + err.Error()}
}

type Message struct {
	To      string
	BCC     []string
	Subject string
	HTML    string
	Text    string
	ID      string // Message-ID without the domain; the same for every attempt of one delivery

	Attachments []Attachment
}

// Attachment is a file sent with the message.
type Attachment struct {
	Name, Type string
	Data       []byte
}

func rid() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Build renders the RFC 5322 message; BCC addresses are deliberately not part of it.
func (c Config) Build(m Message, now time.Time) ([]byte, error) {
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return nil, &SendError{Msg: "invalid recipient address"}
	}
	subj := strings.NewReplacer("\r", " ", "\n", " ").Replace(m.Subject)
	domain := "localhost"
	if i := strings.LastIndex(c.From.Address, "@"); i >= 0 {
		domain = c.From.Address[i+1:]
	}
	var body strings.Builder
	mp := multipart.NewWriter(&body)
	for _, p := range []struct{ ct, s string }{{"text/plain", m.Text}, {"text/html", m.HTML}} {
		h := textproto.MIMEHeader{}
		h.Set("Content-Type", p.ct+"; charset=utf-8")
		h.Set("Content-Transfer-Encoding", "quoted-printable")
		w, err := mp.CreatePart(h)
		if err != nil {
			return nil, err
		}
		q := quotedprintable.NewWriter(w)
		_, _ = q.Write([]byte(p.s))
		_ = q.Close()
	}
	_ = mp.Close()
	ctype, content := `multipart/alternative; boundary="`+mp.Boundary()+`"`, body.String()
	if len(m.Attachments) > 0 {
		ctype, content = mixed(m.Attachments, ctype, content)
	}
	var out strings.Builder
	w := func(k, v string) { out.WriteString(k + ": " + v + "\r\n") }
	w("From", c.From.String())
	w("To", (&mail.Address{Address: to.Address}).String())
	w("Subject", mime.QEncoding.Encode("utf-8", subj))
	w("Date", now.Format(time.RFC1123Z))
	id := m.ID
	if id == "" {
		id = rid()
	}
	w("Message-ID", "<"+id+"@"+domain+">")
	w("MIME-Version", "1.0")
	w("Auto-Submitted", "auto-generated")
	w("Content-Type", ctype)
	out.WriteString("\r\n")
	out.WriteString(strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\n", "\r\n"))
	return []byte(out.String()), nil
}

// mixed wraps the text of the message and the files in multipart/mixed; files are base64 in lines of 76 characters.
func mixed(files []Attachment, altType, alt string) (string, string) {
	var body strings.Builder
	mp := multipart.NewWriter(&body)
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", altType)
	w, _ := mp.CreatePart(h)
	_, _ = w.Write([]byte(alt))
	for _, f := range files {
		name := strings.NewReplacer(`"`, "", "\\", "", "\r", "", "\n", "").Replace(f.Name)
		h := textproto.MIMEHeader{}
		h.Set("Content-Type", f.Type+`; name="`+mime.QEncoding.Encode("utf-8", name)+`"`)
		h.Set("Content-Disposition", `attachment; filename="`+mime.QEncoding.Encode("utf-8", name)+`"`)
		h.Set("Content-Transfer-Encoding", "base64")
		w, _ := mp.CreatePart(h)
		enc := base64.StdEncoding.EncodeToString(f.Data)
		for len(enc) > 76 {
			_, _ = w.Write([]byte(enc[:76] + "\r\n"))
			enc = enc[76:]
		}
		_, _ = w.Write([]byte(enc + "\r\n"))
	}
	_ = mp.Close()
	return `multipart/mixed; boundary="` + mp.Boundary() + `"`, body.String()
}

func (c Config) dial(ctx context.Context) (*smtp.Client, net.Conn, error) {
	d := net.Dialer{Timeout: c.Timeout}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, classify(err, "connect")
	}
	cfg := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12, RootCAs: c.RootCAs}
	step := func() { _ = conn.SetDeadline(time.Now().Add(c.Timeout)) }
	step()
	var base net.Conn = conn
	if c.Security == "tls" {
		base = tls.Client(conn, cfg)
	}
	cl, err := smtp.NewClient(base, c.Host)
	if err != nil {
		conn.Close()
		return nil, nil, classify(err, "greeting")
	}
	if c.Security == "starttls" {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			cl.Close()
			return nil, nil, &SendError{Msg: "the server does not offer STARTTLS; refusing to send unencrypted"}
		}
		step()
		if err := cl.StartTLS(cfg); err != nil {
			cl.Close()
			return nil, nil, classify(err, "starttls")
		}
	}
	return cl, conn, nil
}

// Send delivers one message. The main recipient must be accepted; refused BCC addresses only produce a warning.
func (c Config) Send(ctx context.Context, m Message) (warning string, err error) {
	if !c.Enabled() {
		return "", &SendError{Msg: "SMTP is not configured"}
	}
	raw, err := c.Build(m, time.Now())
	if err != nil {
		return "", err
	}
	to, _ := mail.ParseAddress(m.To)
	if c.Username != "" && c.Security == "none" {
		return "", &SendError{Msg: "refusing to send the SMTP password over an unencrypted connection"}
	}
	cl, conn, err := c.dial(ctx)
	if err != nil {
		return "", err
	}
	defer cl.Close()
	step := func() { _ = conn.SetDeadline(time.Now().Add(c.Timeout)) }
	if c.Username != "" {
		step()
		if err := cl.Auth(smtp.PlainAuth("", c.Username, c.Password, c.Host)); err != nil {
			return "", classify(err, "login")
		}
	}
	step()
	if err := cl.Mail(c.From.Address); err != nil {
		return "", classify(err, "sender")
	}
	step()
	if err := cl.Rcpt(to.Address); err != nil {
		_ = cl.Reset()
		return "", classify(err, "recipient")
	}
	var refused []string
	for _, b := range m.BCC {
		step()
		if err := cl.Rcpt(b); err != nil {
			refused = append(refused, b)
		}
	}
	step()
	w, err := cl.Data()
	if err != nil {
		return "", classify(err, "data")
	}
	if _, err := w.Write(raw); err != nil {
		return "", classify(err, "data")
	}
	if err := w.Close(); err != nil {
		var te *textproto.Error
		if !errors.As(err, &te) { // everything is out but the server's verdict is missing
			e := classify(err, "after the message").(*SendError)
			e.Temporary, e.Unknown = false, true
			return "", e
		}
		return "", classify(err, "data")
	}
	_ = cl.Quit()
	if len(refused) > 0 {
		warning = "BCC refused by the server: " + strings.Join(refused, ", ")
	}
	return warning, nil
}
