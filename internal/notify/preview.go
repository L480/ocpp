package notify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/L480/plugkeeper/internal/mail"
	"github.com/L480/plugkeeper/internal/store"
)

type preview struct {
	html string
	at   time.Time
}

// PreviewResult is the answer of the preview endpoint; HTML itself is served from its own URL.
type PreviewResult struct {
	Subject string `json:"subject"`
	Token   string `json:"token,omitempty"`
	Text    string `json:"text,omitempty"`
	Error   string `json:"error,omitempty"`
	Line    int    `json:"line,omitempty"`
}

// PreviewTemplate renders a template pair for a statement id, an event type or sample data.
func (s *Service) PreviewTemplate(ctx context.Context, scope, subject, body string, statementID int64, eventType string) PreviewResult {
	var data map[string]any
	defS, defB := mail.DefaultSubject, mail.DefaultBody
	if scope == "event" {
		defS, defB = mail.DefaultEventSubject, mail.DefaultEventBody
		samples := mail.SampleEvents(s.St.Currency(ctx))
		ev := samples[0]
		for _, e := range samples {
			if e.Type == eventType {
				ev = e
			}
		}
		data = mail.EventContext(ev)
	} else {
		st, email := mail.SampleStatement(s.St.Loc)
		skipped := 1
		if statementID > 0 {
			if real, err := s.St.GetStatement(ctx, statementID); err == nil {
				st = real
				_, email, _ = s.St.PersonEmail(ctx, st.PersonID)
				skipped = 0
			}
		}
		data = mail.StatementContext(st, email, s.St.Loc, skipped)
	}
	subj, html, err := s.renderEmail(subject, body, defS, defB, data)
	if err != nil {
		var re *mail.RenderError
		res := PreviewResult{Error: err.Error()}
		// the line is part of the message; extract it for the editor
		if errors.As(err, &re) {
			res.Line = re.Line
		}
		return res
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	s.mu.Lock()
	for k, p := range s.previews {
		if time.Since(p.at) > 10*time.Minute {
			delete(s.previews, k)
		}
	}
	if len(s.previews) >= 20 {
		s.previews = map[string]preview{}
	}
	s.previews[tok] = preview{html, time.Now()}
	s.mu.Unlock()
	return PreviewResult{Subject: subj, Token: tok, Text: mail.PlainText(html)}
}

func (s *Service) PreviewHTML(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.previews[token]
	return p.html, ok
}

var _ = store.EventTypes
