package email

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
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

// leaves lists the parts of a message in order, "a>b" for nested ones, and returns the bodies.
func leaves(t *testing.T, ctype string, r io.Reader) (kinds []string, bodies []string, heads []textproto.MIMEHeader) {
	t.Helper()
	mt, params, err := mime.ParseMediaType(ctype)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(mt, "multipart/") {
		t.Fatal(mt)
	}
	mp := multipart.NewReader(r, params["boundary"])
	for {
		p, err := mp.NextPart()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if ct := p.Header.Get("Content-Type"); strings.HasPrefix(ct, "multipart/") {
			k, b, h := leaves(t, ct, p)
			for _, x := range k {
				kinds = append(kinds, strings.TrimPrefix(strings.SplitN(ct, ";", 2)[0], "multipart/")+">"+x)
			}
			bodies, heads = append(bodies, b...), append(heads, h...)
			continue
		}
		b, _ := io.ReadAll(p)
		kinds, bodies, heads = append(kinds, strings.SplitN(p.Header.Get("Content-Type"), ";", 2)[0]), append(bodies, string(b)), append(heads, p.Header)
	}
}

func TestImagesOfTheTextBecomeInlineParts(t *testing.T) {
	img := bytes.Repeat([]byte{0, 255, 7}, 200)
	src := `<img src="data:image/png;base64,` + base64.StdEncoding.EncodeToString(img) + `">`
	m := Message{To: "anna@example.org", Subject: "x", HTML: "<p>Hello</p>" + src + src, Text: "Hello", ID: "abc"}
	raw, err := attachCfg().Build(m, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := mail.ReadMessage(bytes.NewReader(raw))
	if ct := msg.Header.Get("Content-Type"); !strings.HasPrefix(ct, "multipart/alternative") {
		t.Fatal(ct)
	}
	kinds, bodies, heads := leaves(t, msg.Header.Get("Content-Type"), msg.Body)
	if got := strings.Join(kinds, " "); got != "text/plain related>text/html related>image/png related>image/png" {
		t.Fatal(got)
	}
	if want := `<p>Hello</p><img src="cid:image1.abc@example.org"><img src="cid:image2.abc@example.org">`; bodies[1] != want {
		t.Fatalf("%q", bodies[1])
	}
	if heads[2].Get("Content-ID") != "<image1.abc@example.org>" || !strings.HasPrefix(heads[2].Get("Content-Disposition"), "inline;") {
		t.Fatalf("%v", heads[2])
	}
	if got, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(bodies[2], "\r\n", "")); err != nil || !bytes.Equal(got, img) {
		t.Fatal("the image changed", err)
	}
	// together with an attachment
	m.Attachments = []Attachment{{Name: "a.pdf", Type: "application/pdf", Data: []byte("x")}}
	raw, _ = attachCfg().Build(m, time.Now())
	msg, _ = mail.ReadMessage(bytes.NewReader(raw))
	kinds, _, heads = leaves(t, msg.Header.Get("Content-Type"), msg.Body)
	if got := strings.Join(kinds, " "); got != "alternative>text/plain alternative>related>text/html alternative>related>image/png alternative>related>image/png application/pdf" {
		t.Fatal(got)
	}
	if d := heads[4].Get("Content-Disposition"); !strings.HasPrefix(d, "attachment;") {
		t.Fatal(d)
	}
}
