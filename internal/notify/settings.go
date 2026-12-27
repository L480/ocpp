package notify

import (
	"context"
	"encoding/json"
	"net/mail"
	"strconv"
	"strings"

	mailpkg "github.com/L480/plugkeeper/internal/mail"
	"github.com/L480/plugkeeper/internal/store"
)

// MailSettings is stored as separate keys so the template editor and the schedule stay independent.
type MailSettings struct {
	BCC      []string
	Subject  string
	Body     string
	Schedule Schedule
	LastRun  string
}

func LoadMailSettings(ctx context.Context, st *store.Store) MailSettings {
	m := MailSettings{BCC: []string{}, Subject: mailpkg.DefaultSubject, Body: mailpkg.DefaultBody, Schedule: DefaultSchedule}
	if v, ok := st.GetSetting(ctx, "mail.bcc"); ok {
		_ = json.Unmarshal([]byte(v), &m.BCC)
	}
	if v, ok := st.GetSetting(ctx, "mail.subject"); ok {
		m.Subject = v
	}
	if v, ok := st.GetSetting(ctx, "mail.body"); ok {
		m.Body = v
	}
	if v, ok := st.GetSetting(ctx, "mail.schedule"); ok {
		_ = json.Unmarshal([]byte(v), &m.Schedule)
	}
	m.LastRun, _ = st.GetSetting(ctx, "mail.last_run")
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
