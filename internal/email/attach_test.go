package email

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func attachCfg() Config {
	return Config{Host: "x", Port: 25, From: &mail.Address{Name: "Plugkeeper", Address: "noreply@example.org"}}
}

func TestMessageWithoutAttachmentIsNotWrapped(t *testing.T) {
	raw, err := attachCfg().Build(Message{To: "anna@example.org", Subject: "Hi", HTML: "<p>x</p>", Text: "x"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m, _ := mail.ReadMessage(bytes.NewReader(raw))
	mt, _, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if mt != "multipart/alternative" || strings.Contains(string(raw), "Content-Disposition") || strings.Contains(string(raw), "multipart/mixed") {
		t.Fatalf("%s", raw)
	}
}

func TestMessageWithPDFIsMultipartMixed(t *testing.T) {
	data := make([]byte, 1000)
	for i := range data {
		data[i] = byte(i * 7)
	}
	raw, err := attachCfg().Build(Message{To: "anna@example.org", Subject: "Statement ü", HTML: "<p>Hello</p>", Text: "Hello", Attachments: []Attachment{{Name: "statement-2026-001.pdf", Type: "application/pdf", Data: data}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ReplaceAll(string(raw), "\r\n", ""), "\n") {
		t.Fatal("a bare line feed")
	}
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mt, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/mixed" {
		t.Fatalf("%q %v", mt, err)
	}
	outer := multipart.NewReader(m.Body, params["boundary"])
	first, err := outer.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	amt, aparams, _ := mime.ParseMediaType(first.Header.Get("Content-Type"))
	if amt != "multipart/alternative" {
		t.Fatal(amt)
	}
	inner := multipart.NewReader(first, aparams["boundary"])
	var kinds []string
	for {
		p, err := inner.NextPart()
		if err != nil {
			break
		}
		kinds = append(kinds, strings.SplitN(p.Header.Get("Content-Type"), ";", 2)[0])
		b, _ := io.ReadAll(p)
		if !strings.Contains(string(b), "Hello") {
			t.Fatalf("%q", b)
		}
	}
	if strings.Join(kinds, ",") != "text/plain,text/html" {
		t.Fatal(kinds)
	}
	pdf, err := outer.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if pdf.Header.Get("Content-Transfer-Encoding") != "base64" || !strings.HasPrefix(pdf.Header.Get("Content-Type"), "application/pdf") ||
		pdf.Header.Get("Content-Disposition") != `attachment; filename="statement-2026-001.pdf"` {
		t.Fatalf("%v", pdf.Header)
	}
	body, _ := io.ReadAll(pdf) // the reader does not decode base64 for a custom header set; do it here
	for _, line := range strings.Split(strings.TrimRight(string(body), "\r\n"), "\r\n") {
		if len(line) > 76 {
			t.Fatalf("line of %d characters", len(line))
		}
	}
	got, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(string(body), "\r\n", ""))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("the file changed", err)
	}
	if _, err := outer.NextPart(); err != io.EOF {
		t.Fatal("more parts than expected")
	}
}

func TestAttachmentNameCannotInjectHeaders(t *testing.T) {
	raw, _ := attachCfg().Build(Message{To: "anna@example.org", Subject: "x", HTML: "x", Text: "x", Attachments: []Attachment{{Name: "a\"\r\nBcc: evil@example.org.pdf", Type: "application/pdf", Data: []byte("x")}}}, time.Now())
	if strings.Contains(string(raw), "\r\nBcc:") {
		t.Fatalf("%s", raw)
	}
}
