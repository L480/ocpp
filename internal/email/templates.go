package email

import (
	"encoding/base64"
	"fmt"
	"time"

	"github.com/mitsuhiko/minijinja/minijinja-go/v2/value"

	"github.com/L480/plugkeeper/internal/store"
)

const DefaultSubject = `Your charging statement for {{ statement.period }}`

const DefaultBody = `<div style="font-family:-apple-system,'Segoe UI',Roboto,Arial,sans-serif;font-size:15px;line-height:1.45;max-width:640px">
<p>Hi {{ person.name }},</p>
<p>In {{ statement.period }} you charged {{ statement.energy_kwh|kwh }} in {{ statement.session_count }} session{{ "s" if statement.session_count != 1 else "" }}. {% if statement.record_only %}The total is <strong>{{ statement.total|money }}</strong> (statement {{ statement.number }}).{% elif statement.paid %}Statement {{ statement.number }} is already paid, nothing is due.{% else %}The amount due is <strong>{{ statement.total|money }}</strong> (statement {{ statement.number }}).{% endif %}</p>
<table cellpadding="0" cellspacing="0" style="border-collapse:collapse;width:100%;font-size:14px">
<thead><tr>
<th align="left" style="padding:6px 8px 6px 0;border-bottom:2px solid #888">Date</th>
<th align="left" style="padding:6px 8px;border-bottom:2px solid #888">Time</th>
<th align="left" style="padding:6px 8px;border-bottom:2px solid #888">Card</th>
<th align="right" style="padding:6px 8px;border-bottom:2px solid #888">Energy</th>
<th align="right" style="padding:6px 8px;border-bottom:2px solid #888">{{ currency.unit }}</th>
<th align="right" style="padding:6px 0 6px 8px;border-bottom:2px solid #888">Amount</th>
</tr></thead>
<tbody>
{% for s in sessions %}<tr>
<td style="padding:6px 8px 6px 0;border-bottom:1px solid #8884;white-space:nowrap">{{ s.date }}</td>
<td style="padding:6px 8px;border-bottom:1px solid #8884">{{ s.start }} – {{ s.end }}</td>
<td style="padding:6px 8px;border-bottom:1px solid #8884">{{ s.card }}</td>
<td align="right" style="padding:6px 8px;border-bottom:1px solid #8884;white-space:nowrap">{{ s.energy_kwh|kwh }}</td>
<td align="right" style="padding:6px 8px;border-bottom:1px solid #8884">{{ s.price_ct }}</td>
<td align="right" style="padding:6px 0 6px 8px;border-bottom:1px solid #8884;white-space:nowrap">{{ s.amount|money }}</td>
</tr>
{% endfor %}</tbody>
<tfoot><tr>
<td style="padding:8px 8px 6px 0"><strong>Total</strong></td><td></td><td></td>
<td align="right" style="padding:8px 8px 6px"><strong>{{ statement.energy_kwh|kwh }}</strong></td>
<td></td>
<td align="right" style="padding:8px 0 6px 8px;white-space:nowrap"><strong>{{ statement.total|money }}</strong></td>
</tr></tfoot>
</table>
{% if skipped_sessions %}<p style="font-size:13px;opacity:.75">{{ skipped_sessions }} earlier session{{ "s" if skipped_sessions != 1 else "" }} up to {{ statement.period_end }} {{ "are" if skipped_sessions != 1 else "is" }} not included yet (waiting for a check or a price) and will show up on a later statement.</p>{% endif %}
</div>
`

// PaymentBlock goes below the text when the payment code is switched on and the text does not place it itself.
const PaymentBlock = `<div style="font-family:-apple-system,'Segoe UI',Roboto,Arial,sans-serif;font-size:15px;line-height:1.45;max-width:640px;margin-top:24px">
<p style="margin:0 0 8px"><strong>Pay by bank transfer</strong></p>
<table cellpadding="0" cellspacing="0" style="border-collapse:collapse;font-size:14px">
<tr><td style="padding:3px 12px 3px 0;opacity:.7">Account holder</td><td>{{ payment.holder }}</td></tr>
<tr><td style="padding:3px 12px 3px 0;opacity:.7">IBAN</td><td>{{ payment.iban }}</td></tr>
<tr><td style="padding:3px 12px 3px 0;opacity:.7">Reference</td><td>{{ payment.reference }}</td></tr>
<tr><td style="padding:3px 12px 3px 0;opacity:.7">Amount</td><td>{{ statement.total|money }}</td></tr>
</table>
<p style="margin:12px 0 4px"><img src="{{ payment.qr }}" width="200" height="200" alt="QR code for the bank transfer" style="display:block"></p>
<p style="margin:0;font-size:13px;opacity:.75">Scan the code with your banking app to pre-fill the transfer details.</p>
</div>
`

const DefaultEventSubject = `[Plugkeeper] {{ event.summary }}`

const DefaultEventBody = `<div style="font-family:-apple-system,'Segoe UI',Roboto,Arial,sans-serif;font-size:15px;line-height:1.45;max-width:640px">
<p style="font-size:16px"><strong>{{ event.summary }}</strong></p>
<table cellpadding="0" cellspacing="0" style="border-collapse:collapse;font-size:14px">
<tr><td style="padding:3px 12px 3px 0;opacity:.7">Event</td><td>{{ event.type }}</td></tr>
<tr><td style="padding:3px 12px 3px 0;opacity:.7">When</td><td>{{ event.occurred_at|datetime }}{{ " (reported late)" if event.late else "" }}</td></tr>
{% if event.charge_point %}<tr><td style="padding:3px 12px 3px 0;opacity:.7">Charger</td><td>{{ event.charge_point }}</td></tr>{% endif %}
{% if event.person %}<tr><td style="padding:3px 12px 3px 0;opacity:.7">Person</td><td>{{ event.person }}</td></tr>{% endif %}
{% if event.card %}<tr><td style="padding:3px 12px 3px 0;opacity:.7">Card</td><td>{{ event.card }}</td></tr>{% endif %}
{% if event.session %}<tr><td style="padding:3px 12px 3px 0;opacity:.7">Energy</td><td>{{ event.session.energy_kwh|kwh }}</td></tr>{% endif %}
{% if event.session and event.session.amount_cents is not none %}<tr><td style="padding:3px 12px 3px 0;opacity:.7">Amount</td><td>{{ event.session.amount_cents|money }}</td></tr>{% endif %}
</table>
</div>
`

// StatementContext builds the template data of a statement email; money values are integer cents.
func StatementContext(st store.Statement, email string, loc *time.Location, skipped int) map[string]any {
	rows := make([]any, 0, len(st.Items))
	var first, last time.Time
	for _, it := range st.Items {
		s := it.StartedAt.In(loc)
		end := ""
		var dur int64
		if it.StoppedAt != nil {
			e := it.StoppedAt.In(loc)
			end = e.Format("15:04")
			if e.Format(time.DateOnly) != s.Format(time.DateOnly) { // past midnight: also right in a text that only has the day of the start
				end = e.Format("2006-01-02 15:04")
			}
			dur = int64(it.StoppedAt.Sub(it.StartedAt) / time.Second)
		}
		rows = append(rows, map[string]any{
			"date": s.Format("2006-01-02"), "start": s.Format("15:04"), "end": end, "duration": fmt.Sprintf("%d:%02d", dur/3600, dur%3600/60),
			"energy_kwh": float64(it.EnergyWh) / 1000, "price_ct": fmt.Sprintf("%.2f", float64(it.PriceE4)/100), "amount": it.AmountCents,
			"card": it.CardLabel, "charge_point": it.CPName,
		})
		if first.IsZero() || it.StartedAt.Before(first) {
			first = it.StartedAt
		}
		if it.StartedAt.After(last) {
			last = it.StartedAt
		}
	}
	end, _ := time.ParseInLocation("2006-01-02", st.PeriodEnd, loc)
	start := ""
	if !first.IsZero() {
		start = first.In(loc).Format("2006-01-02")
	}
	return map[string]any{
		"person": map[string]any{"name": st.PersonName, "email": email, "details": st.Details},
		"statement": map[string]any{"number": st.Number, "created_at": st.CreatedAt.Format(time.RFC3339), "total": st.TotalCents, "energy_kwh": float64(st.TotalWh) / 1000,
			"session_count": st.Count, "period_start": start, "period_end": st.PeriodEnd, "paid": st.PaidAt != nil, "record_only": st.RecordOnly, "period": period(first, last, end, loc)},
		"sessions": rows, "skipped_sessions": skipped, "payment": nil,
		"month": end.Format("January 2006"), "month_iso": end.Format("2006-01"),
	}
}

// PaymentContext is what a text gets as payment; the image is part of the text and becomes an inline part of the message when it is sent.
func PaymentContext(holder, iban, reference string, png []byte) map[string]any {
	return map[string]any{"holder": holder, "iban": iban, "reference": reference, "qr": value.FromSafeString("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))}
}

// period names the months the sessions are in: "February 2026", "January – February 2026" or across years in full.
// Without sessions it is the month of the period end.
func period(first, last, end time.Time, loc *time.Location) string {
	if first.IsZero() {
		return end.Format("January 2006")
	}
	a, b := first.In(loc), last.In(loc)
	switch {
	case a.Year() == b.Year() && a.Month() == b.Month():
		return a.Format("January 2006")
	case a.Year() == b.Year():
		return a.Format("January") + " – " + b.Format("January 2006")
	}
	return a.Format("January 2006") + " – " + b.Format("January 2006")
}

// SampleStatement is fictional data for previews and the validity check on save.
func SampleStatement(loc *time.Location) (store.Statement, string) {
	t := time.Date(2026, 11, 3, 17, 40, 0, 0, loc).UTC()
	e := t.Add(2 * time.Hour)
	items := []store.StatementItem{
		{SessionID: 1, StartedAt: t, StoppedAt: &e, EnergyWh: 18420, PriceE4: 3436, AmountCents: 633, CardLabel: "Blue fob", CPName: "Garage"},
		{SessionID: 2, StartedAt: t.AddDate(0, 0, 9).Add(5 * time.Hour), StoppedAt: ptr(e.AddDate(0, 0, 9).Add(10*time.Hour + 32*time.Minute)), EnergyWh: 22050, PriceE4: 3436, AmountCents: 758, CardLabel: "Blue fob", CPName: "Garage"},
		{SessionID: 3, StartedAt: t.AddDate(0, 0, 20), StoppedAt: ptr(e.AddDate(0, 0, 20).Add(30 * time.Minute)), EnergyWh: 9100, PriceE4: 2890, AmountCents: 263, CardLabel: "Keyring", CPName: "Garage"},
	}
	return store.Statement{ID: 1, Number: "2026-001", PersonName: "Anna", PeriodEnd: "2026-11-30", CreatedAt: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
		TotalWh: 49570, TotalCents: 1654, Count: 3, Status: "open", Items: items}, "anna@example.org"
}

func ptr[T any](v T) *T { return &v }

// EventContext flattens an event; every key exists so strict templates never trip over a missing one.
func EventContext(e store.Event) map[string]any {
	sess := any(nil)
	if e.Session != nil {
		var end any
		if e.Session.End != nil {
			end = e.Session.End.Format(time.RFC3339)
		}
		var price any
		if e.Session.PriceCtKWh != nil {
			price = *e.Session.PriceCtKWh
		}
		var amount any
		if e.Session.AmountCents != nil {
			amount = *e.Session.AmountCents
		}
		sess = map[string]any{"id": e.Session.ID, "start": e.Session.Start.Format(time.RFC3339), "end": end, "energy_wh": e.Session.EnergyWh,
			"energy_kwh": float64(e.Session.EnergyWh) / 1000, "amount_cents": amount, "price_ct_kwh": price, "currency": e.Session.Currency, "reason": e.Session.Reason}
	}
	var conn any
	if e.Connector != nil {
		conn = *e.Connector
	}
	detail := map[string]any{}
	for k, v := range e.Detail {
		detail[k] = v
	}
	return map[string]any{"event": map[string]any{"id": e.ID, "type": e.Type, "occurred_at": e.OccurredAt.Format(time.RFC3339), "recorded_at": e.RecordedAt.Format(time.RFC3339),
		"late": e.Late, "charge_point": e.ChargePoint, "connector": conn, "person": e.Person, "card": e.Card, "summary": e.Summary, "session": sess, "detail": detail}}
}

// SampleEvents returns one fictional event per type.
func SampleEvents(cur store.Currency) []store.Event {
	now := time.Date(2026, 12, 27, 14, 5, 0, 0, time.UTC)
	c := 1
	sess := &store.EvSession{ID: 4711, Start: now.Add(-2 * time.Hour), End: ptr(now), EnergyWh: 18420, AmountCents: ptr(int64(633)), PriceCtKWh: ptr(34.36), Currency: cur.Code, Reason: "Local"}
	base := func(typ, sum string) store.Event {
		return store.Event{ID: "evt_sample_" + typ, Type: typ, OccurredAt: now, RecordedAt: now, ChargePoint: "WB1", Connector: &c, Summary: sum}
	}
	out := []store.Event{}
	add := func(e store.Event) { out = append(out, e) }
	e := base("session.started", "Anna started charging on Garage.")
	e.Person, e.Card = "Anna", "Blue fob"
	e.Session = &store.EvSession{ID: 4711, Start: now, Currency: cur.Code}
	add(e)
	e = base("session.completed", "Anna charged 18.42 kWh on Garage ("+cur.Format(633)+").")
	e.Person, e.Card, e.Session = "Anna", "Blue fob", sess
	add(e)
	e = base("session.corrected", "Anna's session on Garage was corrected: 16.00 kWh became 18.42 kWh.")
	e.Person, e.Card, e.Session, e.Detail = "Anna", "Blue fob", sess, map[string]any{"previous_kwh": "16.00"}
	add(e)
	e = base("session.needs_review", "A session on Garage needs a review: estimated.")
	e.Person, e.Session, e.Detail = "Anna", sess, map[string]any{"reasons": "estimated"}
	add(e)
	e = base("card.rejected", "Card 04AABBCC was refused on Garage: unknown card.")
	e.Card, e.Detail = "04AABBCC", map[string]any{"reason": "unknown card"}
	add(e)
	e = base("limit.reached", "Clara reached the monthly limit on Garage; charging is being stopped.")
	e.Person, e.Session = "Clara", sess
	add(e)
	e = base("car.done", "Anna's car has finished charging on Garage but is still plugged in.")
	e.Person, e.Card, e.Session = "Anna", "Blue fob", sess
	add(e)
	e = base("charge_point.offline", "Garage has been offline for 15 minutes.")
	e.Detail = map[string]any{"minutes": 15}
	add(e)
	add(base("charge_point.online", "Garage is back online."))
	e = base("charge_point.error", "Garage reports GroundFailure (Faulted).")
	e.Detail = map[string]any{"error_code": "GroundFailure", "status": "Faulted"}
	add(e)
	add(base("charge_point.error_cleared", "Garage no longer reports an error."))
	e = base("charge_point.free", "Garage is available again.")
	e.Connector = nil
	add(e)
	e = base("charge_point.unknown", "An unknown charger \"WB9\" tried to connect.")
	e.ChargePoint, e.Connector = "WB9", nil
	add(e)
	e = base("energy.unattributed", "1.20 kWh were drawn on Garage outside any recorded session.")
	e.Detail = map[string]any{"wh": 1200, "kwh": "1.20"}
	add(e)
	e = base("statement.created", "Statement 2026-001 for Anna was created: "+cur.Format(1654)+".")
	e.Person, e.ChargePoint, e.Connector = "Anna", "", nil
	e.Detail = map[string]any{"number": "2026-001", "total": "16.54", "total_cents": 1654, "sessions": 3}
	add(e)
	e = base("delivery.failed", "A webhook delivery failed for good: HTTP 404.")
	e.ChargePoint, e.Connector = "", nil
	e.Detail = map[string]any{"channel_type": "webhook", "error": "HTTP 404"}
	add(e)
	return out
}
