package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// EventTypes lists every event in a stable order.
var EventTypes = []string{
	"session.started", "session.completed", "session.corrected", "session.needs_review", "card.rejected", "limit.reached",
	"charge_point.offline", "charge_point.online", "charge_point.error", "charge_point.error_cleared", "charge_point.unknown",
	"energy.unattributed", "statement.created", "delivery.failed",
}

type EvSession struct {
	ID          int64      `json:"id"`
	Start       time.Time  `json:"start"`
	End         *time.Time `json:"end"`
	EnergyWh    int64      `json:"energy_wh"`
	AmountCents *int64     `json:"amount_cents"`
	PriceCtKWh  *float64   `json:"price_ct_kwh"`
	Currency    string     `json:"currency,omitempty"`
	Reason      string     `json:"reason,omitempty"`
}

// Event is what channels receive; it is written in the same transaction as the state change.
type Event struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	OccurredAt  time.Time      `json:"occurred_at"`
	RecordedAt  time.Time      `json:"recorded_at"`
	Late        bool           `json:"late"`
	ChargePoint string         `json:"charge_point,omitempty"`
	Connector   *int           `json:"connector,omitempty"`
	Person      string         `json:"person,omitempty"`
	Card        string         `json:"card,omitempty"`
	Session     *EvSession     `json:"session,omitempty"`
	Detail      map[string]any `json:"detail,omitempty"`
	Summary     string         `json:"summary"`

	PersonID int64 `json:"-"`
}

func newEventID() string {
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	return "evt_" + hex.EncodeToString(b)
}

func kwhText(wh int64) string { return fmt.Sprintf("%.2f kWh", float64(wh)/1000) }

func (e *Event) summarize(cpName string, cur Currency) string {
	who := e.Person
	if who == "" {
		who = "Someone"
	}
	cp := cpName
	if cp == "" {
		cp = e.ChargePoint
	}
	d := func(k string) string { return fmt.Sprint(e.Detail[k]) }
	switch e.Type {
	case "session.started":
		return who + " started charging on " + cp + "."
	case "session.completed":
		s := who + " charged " + kwhText(e.Session.EnergyWh) + " on " + cp
		if e.Session.AmountCents != nil {
			s += " (" + cur.Format(*e.Session.AmountCents) + ")"
		}
		return s + "."
	case "session.corrected":
		return who + "'s session on " + cp + " was corrected: " + d("previous_kwh") + " kWh became " + kwhText(e.Session.EnergyWh) + "."
	case "session.needs_review":
		return "A session on " + cp + " needs a review: " + d("reasons") + "."
	case "card.rejected":
		return "Card " + e.Card + " was refused on " + cp + ": " + d("reason") + "."
	case "limit.reached":
		if e.Session.End != nil {
			return who + " reached the monthly limit on " + cp + "."
		}
		return who + " reached the monthly limit on " + cp + "; charging is being stopped."
	case "charge_point.offline":
		return cp + " has been offline for " + d("minutes") + " minutes."
	case "charge_point.online":
		return cp + " is back online."
	case "charge_point.error":
		return cp + " reports " + d("error_code") + " (" + d("status") + ")."
	case "charge_point.error_cleared":
		return cp + " no longer reports an error."
	case "charge_point.unknown":
		return "An unknown charger \"" + e.ChargePoint + "\" tried to connect."
	case "energy.unattributed":
		return d("kwh") + " kWh were drawn on " + cp + " outside any recorded session."
	case "statement.created":
		return "Statement " + d("number") + " for " + e.Person + " was created: " + strings.Replace(cur.Money, "#", d("total"), 1) + "."
	case "delivery.failed":
		return "A " + d("channel_type") + " delivery failed for good: " + d("error") + "."
	}
	return e.Type
}

// emit writes an event inside the caller's transaction. A non-empty key suppresses the event when
// one with the same key was recorded within the window (0 = ever).
func emit(ctx context.Context, q dbq, now time.Time, e Event, key string, within time.Duration) error {
	if key != "" {
		var n int
		cut := "0000"
		if within > 0 {
			cut = ts(now.Add(-within))
		}
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE key=? AND recorded_at>=?`, key, cut).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
	}
	var cpName string
	if e.ChargePoint != "" {
		_ = q.QueryRowContext(ctx, `SELECT name FROM charge_points WHERE id=?`, e.ChargePoint).Scan(&cpName)
	}
	e.ID, e.RecordedAt = newEventID(), now.UTC().Truncate(time.Second)
	if e.OccurredAt.IsZero() {
		e.OccurredAt = e.RecordedAt
	}
	e.OccurredAt = e.OccurredAt.UTC().Truncate(time.Second)
	e.Late = e.RecordedAt.Sub(e.OccurredAt) > 5*time.Minute
	cur := currency(ctx, q)
	if e.Session != nil {
		e.Session.Currency = cur.Code
	}
	e.Summary = e.summarize(cpName, cur)
	b, _ := json.Marshal(e)
	_, err := q.ExecContext(ctx, `INSERT INTO events(id,type,occurred_at,recorded_at,cp_id,person_id,key,data) VALUES(?,?,?,?,?,?,?,?)`,
		e.ID, e.Type, ts(e.OccurredAt), ts(e.RecordedAt), e.ChargePoint, e.PersonID, key, string(b))
	return err
}

// sessionEvent builds an event from the session as it is inside the transaction.
func (s *Store) sessionEvent(ctx context.Context, tx *sql.Tx, typ string, id int64, occurred time.Time, key string, detail ...map[string]any) error {
	pb, err := loadPrices(ctx, tx)
	if err != nil {
		return err
	}
	x, err := scanSession(tx.QueryRowContext(ctx, sessionSQL+`WHERE s.id=?`, id), pb, s.Now())
	if err != nil {
		return err
	}
	c := x.Connector
	e := Event{Type: typ, OccurredAt: occurred, ChargePoint: x.CP, Connector: &c, Person: x.PersonName, Card: x.CardLabel,
		Session: &EvSession{ID: x.ID, Start: x.StartedAt, End: x.StoppedAt, EnergyWh: x.EnergyWh, AmountCents: x.AmountCents, Reason: x.StopReason}}
	if x.PersonID != nil {
		e.PersonID = *x.PersonID
	}
	if x.PriceE4 != nil {
		p := float64(*x.PriceE4) / 100
		e.Session.PriceCtKWh = &p
	}
	if typ == "session.needs_review" {
		e.Detail = map[string]any{"reasons": strings.Join(x.ReviewReasons, ", ")}
	}
	if len(detail) > 0 {
		e.Detail = detail[0]
	}
	if err := emit(ctx, tx, s.Now(), e, key, 0); err != nil {
		return err
	}
	return nil
}

func announceOnce(ctx context.Context, tx *sql.Tx, key string, now time.Time) (bool, error) {
	r, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO announced(key,at) VALUES(?,?)`, key, ts(now))
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// gapEvent announces energy that went through the connector between the previous session and this one, once per session,
// whatever made the gap appear: a start, a late lower stop of the previous session, a replay.
func (s *Store) gapEvent(ctx context.Context, tx *sql.Tx, pb *PriceBook, id int64) error {
	x, err := scanSession(tx.QueryRowContext(ctx, sessionSQL+`WHERE s.id=?`, id), pb, s.Now())
	if err != nil || x.GapBeforeWh == nil {
		return err
	}
	first, err := announceOnce(ctx, tx, fmt.Sprintf("gap:%d", x.ID), s.Now())
	if err != nil || !first || s.byOperator {
		return err
	}
	c := x.Connector
	return emit(ctx, tx, s.Now(), Event{Type: "energy.unattributed", OccurredAt: x.StartedAt, ChargePoint: x.CP, Connector: &c,
		Detail: map[string]any{"wh": *x.GapBeforeWh, "kwh": fmt.Sprintf("%.2f", float64(*x.GapBeforeWh)/1000), "session": x.ID}}, "", 0)
}

// announceFinished sends session.completed once the end of a finished session has been stable for 2 minutes, and
// session.corrected when it later changes by more than 100 Wh or ends at another time.
func (s *Store) announceFinished(ctx context.Context, tx *sql.Tx) error {
	type row struct {
		id, wh, was int64
		end         string
		first       bool
	}
	list, err := collect(func(r scanner) (x row, err error) {
		var end, evEnd sql.NullString
		var was sql.NullInt64
		err = r.Scan(&x.id, &x.wh, &end, &evEnd, &was)
		x.end, x.was, x.first = end.String, was.Int64, !evEnd.Valid
		return
	})(tx.QueryContext(ctx, `SELECT id,energy_wh,stopped_at,ev_end,ev_energy FROM sessions WHERE state<>'active' AND ignored=0 AND changed_at<=?
		AND (ev_end IS NULL OR stopped_at IS NOT ev_end OR abs(energy_wh-ev_energy)>?)`, ts(s.Now().Add(-2*time.Minute)), tolerance))
	if err != nil {
		return err
	}
	for _, r := range list {
		typ, key := "session.corrected", ""
		if r.first {
			typ, key = "session.completed", fmt.Sprintf("done:%d", r.id)
		}
		if err := s.sessionEvent(ctx, tx, typ, r.id, pt(r.end), key, map[string]any{"previous_kwh": fmt.Sprintf("%.2f", float64(r.was)/1000)}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET ev_end=?,ev_energy=? WHERE id=?`, r.end, r.wh, r.id); err != nil {
			return err
		}
	}
	return nil
}

// ListEvents returns recorded events, newest first.
func (s *Store) ListEvents(ctx context.Context, typ string, from, to *time.Time, limit int) ([]Event, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q, args := `SELECT data FROM events WHERE 1=1`, []any{}
	if typ != "" {
		q, args = q+` AND type=?`, append(args, typ)
	}
	if from != nil {
		q, args = q+` AND recorded_at>=?`, append(args, ts(*from))
	}
	if to != nil {
		q, args = q+` AND recorded_at<?`, append(args, ts(*to))
	}
	return collect(func(r scanner) (e Event, err error) {
		var d string
		if err = r.Scan(&d); err == nil {
			err = json.Unmarshal([]byte(d), &e)
		}
		return
	})(s.r.QueryContext(ctx, q+` ORDER BY seq DESC LIMIT ?`, append(args, limit)...))
}

func (s *Store) EmitInFailedTx(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		_ = emit(ctx, tx, s.Now(), Event{Type: "charge_point.online", ChargePoint: "WB1"}, "", 0)
		return fmt.Errorf("simulated failure after the event")
	})
}
