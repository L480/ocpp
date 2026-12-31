package notify

import (
	"context"
	"encoding/json"
	"net/mail"
	"strconv"
	"strings"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/store"
)

// EmailSettings is stored as separate keys so the template editor and the schedule stay independent.
type EmailSettings struct {
	BCC      []string
	Subject  string
	Body     string
	Schedule Schedule
	LastRun  string
	// AttachPDF attaches the statement as a PDF to its email, PaymentQR shows the code for the bank transfer in the text
	AttachPDF, PaymentQR bool
}

func LoadEmailSettings(ctx context.Context, st *store.Store) EmailSettings {
	m := EmailSettings{BCC: []string{}, Subject: email.DefaultSubject, Body: email.DefaultBody, Schedule: DefaultSchedule}
	if v, ok := st.GetSetting(ctx, "email.bcc"); ok {
		_ = json.Unmarshal([]byte(v), &m.BCC)
	}
	if v, ok := st.GetSetting(ctx, "email.subject"); ok {
		m.Subject = v
	}
	if v, ok := st.GetSetting(ctx, "email.body"); ok {
		m.Body = v
	}
	if v, ok := st.GetSetting(ctx, "email.schedule"); ok {
		_ = json.Unmarshal([]byte(v), &m.Schedule)
	}
	m.AttachPDF, m.PaymentQR = st.Flag(ctx, "email.attach_pdf"), st.Flag(ctx, "email.payment_qr")
	m.LastRun, _ = st.GetSetting(ctx, "email.last_run")
	return m
}

// CleanAddresses validates a list, drops duplicates and the excluded address, and caps it at 10.
func CleanAddresses(in []string, exclude string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{strings.ToLower(exclude): true}
	for _, raw := range in {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		a, err := mail.ParseAddress(raw)
		if err != nil || a.Address != raw {
			return nil, store.Bad("Invalid email address: %s", raw)
		}
		k := strings.ToLower(a.Address)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, a.Address)
	}
	if len(out) > 10 {
		return nil, store.Bad("At most 10 addresses are allowed")
	}
	return out, nil
}

func OfflineMinutes(ctx context.Context, st *store.Store) int {
	if v, ok := st.GetSetting(ctx, "notify.offline_minutes"); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			return n
		}
	}
	return 15
}
