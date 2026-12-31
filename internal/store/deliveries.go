package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Delivery is one outgoing message (statement email, notification or test) on the shared queue.
type Delivery struct {
	RenderedPaid  bool       `json:"-"`
	ID            int64      `json:"id"`
	ExtID         string     `json:"ext_id"`  // random, the same for every attempt: Message-ID and X-Plugkeeper-Delivery
	Purpose       string     `json:"purpose"` // statement, notification, test
	Type          string     `json:"type"`    // email, webhook
	Trigger       string     `json:"trigger"` // scheduled, manual, test, event
	ChannelID     *int64     `json:"channel_id"`
	ChannelName   string     `json:"channel_name"`
	EventID       string     `json:"event_id,omitempty"`
	EventType     string     `json:"event_type,omitempty"`
	StatementID   *int64     `json:"statement_id"`
	PersonID      *int64     `json:"person_id"`
	Period        string     `json:"period,omitempty"`
	Recipient     string     `json:"recipient"`
	BCC           []string   `json:"bcc"`
	Subject       string     `json:"subject"`
	Body          string     `json:"body,omitempty"`
	ContentType   string     `json:"content_type,omitempty"`
	State         string     `json:"state"`
	Attempts      int        `json:"attempts"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
	CreatedAt     time.Time  `json:"created_at"`
	SentAt        *time.Time `json:"sent_at"`
	LastError     string     `json:"last_error"`
	HTTPStatus    int        `json:"http_status,omitempty"`
	Warning       string     `json:"warning,omitempty"`
	AttachPDF     bool       `json:"attach_pdf"`
}

const delCols = `id,ext_id,purpose,type,trigger,channel_id,channel_name,event_id,event_type,statement_id,person_id,period,recipient,bcc,subject,body,content_type,state,attempts,next_attempt_at,created_at,sent_at,last_error,http_status,warning,attach_pdf`

func scanDelivery(r interface{ Scan(...any) error }) (Delivery, error) {
	var d Delivery
	var ch, st, pe sql.NullInt64
	var bcc, next, cr string
	var sent sql.NullString
	err := r.Scan(&d.ID, &d.ExtID, &d.Purpose, &d.Type, &d.Trigger, &ch, &d.ChannelName, &d.EventID, &d.EventType, &st, &pe, &d.Period, &d.Recipient, &bcc, &d.Subject, &d.Body,
		&d.ContentType, &d.State, &d.Attempts, &next, &cr, &sent, &d.LastError, &d.HTTPStatus, &d.Warning, &d.AttachPDF)
	d.ChannelID, d.StatementID, d.PersonID = nullInt(ch), nullInt(st), nullInt(pe)
	d.NextAttemptAt, d.CreatedAt, d.SentAt = pt(next), pt(cr), ptp(sent)
	_ = json.Unmarshal([]byte(bcc), &d.BCC)
	if d.BCC == nil {
		d.BCC = []string{}
	}
	return d, err
}

func (d *Delivery) checkStatement(ctx context.Context, tx *sql.Tx) error {
	if d.StatementID == nil || d.Purpose != "statement" {
		return nil
	}
	var cancelled, paid bool
	if err := tx.QueryRowContext(ctx, `SELECT cancelled_at IS NOT NULL,paid_at IS NOT NULL FROM statements WHERE id=?`, *d.StatementID).Scan(&cancelled, &paid); err != nil {
		return notFound(err)
	}
	if cancelled {
		return Conflict("A cancelled statement cannot be emailed")
	}
	if paid != d.RenderedPaid {
		d.Subject, d.Body = "", ""
	}
	return nil
}

// InsertDelivery queues a delivery as pending; q may be a transaction.
func (s *Store) InsertDelivery(ctx context.Context, q *sql.Tx, d Delivery) (int64, error) {
	if err := d.checkStatement(ctx, q); err != nil {
		return 0, err
	}
	now := s.Now()
	if d.BCC == nil {
		d.BCC = []string{}
	}
	bcc, _ := json.Marshal(d.BCC)
	state := "pending"
	if d.State == "failed" { // rendering failed: keep the entry so it shows up with its error
		state = "failed"
	}
	d.ExtID = newUUID()
	r, err := q.ExecContext(ctx, `INSERT INTO deliveries(ext_id,purpose,type,trigger,channel_id,channel_name,event_id,event_type,statement_id,person_id,period,recipient,bcc,subject,body,content_type,state,last_error,next_attempt_at,created_at,attach_pdf)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		d.ExtID, d.Purpose, d.Type, d.Trigger, d.ChannelID, d.ChannelName, d.EventID, d.EventType, d.StatementID, d.PersonID, d.Period, d.Recipient, string(bcc), d.Subject, d.Body, d.ContentType, state, d.LastError, ts(now), ts(now), d.AttachPDF)
	if err != nil {
		return 0, err
	}
	d.ID, _ = r.LastInsertId()
	if state == "failed" {
		if res, _ := statKey(d); res != "" {
			if err := bump(ctx, q, fmt.Sprintf(res, "failed")); err != nil {
				return 0, err
			}
		}
		if err := s.raiseFailed(ctx, q, d, d.LastError); err != nil {
			return 0, err
		}
	}
	return d.ID, nil
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// QueueDelivery inserts a delivery in its own transaction.
func (s *Store) QueueDelivery(ctx context.Context, d Delivery) (int64, error) {
	l, err := s.QueueDeliveries(ctx, d)
	if err != nil {
		return 0, err
	}
	return l[0], nil
}

// QueueDeliveries inserts all deliveries in one transaction. An email of a statement is refused if the statement was
// cancelled: the check belongs to the transaction that queues it.
func (s *Store) QueueDeliveries(ctx context.Context, ds ...Delivery) ([]int64, error) {
	var out []int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, d := range ds {
			id, err := s.InsertDelivery(ctx, tx, d)
			if err != nil {
				return err
			}
			out = append(out, id)
		}
		return nil
	})
	return out, err
}

type EventRow struct {
	Seq   int64
	Event Event
}

// OpenEvents returns events that have not been fanned out to channels yet.
func (s *Store) OpenEvents(ctx context.Context, limit int) ([]EventRow, error) {
	return collect(func(r scanner) (e EventRow, err error) {
		var data string
		if err = r.Scan(&e.Seq, &data); err == nil {
			err = json.Unmarshal([]byte(data), &e.Event)
		}
		var pid int64
		_ = s.r.QueryRowContext(ctx, `SELECT person_id FROM events WHERE seq=?`, e.Seq).Scan(&pid)
		e.Event.PersonID = pid
		return
	})(s.r.QueryContext(ctx, `SELECT seq,data FROM events WHERE dispatched=0 ORDER BY seq LIMIT ?`, limit))
}

// Dispatch queues the deliveries of one event and marks it done in one transaction.
func (s *Store) Dispatch(ctx context.Context, seq int64, list []Delivery) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, d := range list {
			if _, err := s.InsertDelivery(ctx, tx, d); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE events SET dispatched=1 WHERE seq=?`, seq)
		return err
	})
}

// Claim takes the oldest due delivery (or only the given one) and marks it as sending before anything goes out.
// A delivery whose channel was deleted meanwhile is dismissed instead.
func (s *Store) Claim(ctx context.Context, only int64) (*Delivery, error) {
	var out *Delivery
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for out == nil {
			d, err := scanDelivery(tx.QueryRowContext(ctx, `SELECT `+delCols+` FROM deliveries WHERE state='pending' AND next_attempt_at<=? AND created_at>=?
				AND (statement_id IS NULL OR statement_id IN (SELECT id FROM statements WHERE cancelled_at IS NULL)) AND (?=0 OR id=?) ORDER BY id LIMIT 1`, ts(s.Now()), ts(s.Now().Add(-24*time.Hour)), only, only))
			if err == sql.ErrNoRows {
				return nil
			}
			if err != nil {
				return err
			}
			if gone, err := channelGone(ctx, tx, d); err != nil {
				return err
			} else if gone != "" {
				if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='dismissed',last_error=? WHERE id=?`, gone, d.ID); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='sending',attempts=attempts+1 WHERE id=?`, d.ID); err != nil {
				return err
			}
			d.State, d.Attempts = "sending", d.Attempts+1
			out = &d
		}
		return nil
	})
	return out, err
}

// channelGone says why nothing may leave through the channel of a delivery: it was deleted, or switched off (only an explicit
// channel test still goes through a disabled one). "" means it may go.
func channelGone(ctx context.Context, q dbq, d Delivery) (string, error) {
	if d.ChannelID == nil {
		return "", nil
	}
	var del sql.NullString
	var on bool
	err := q.QueryRowContext(ctx, `SELECT deleted_at,enabled FROM channels WHERE id=?`, *d.ChannelID).Scan(&del, &on)
	switch {
	case err == sql.ErrNoRows || del.Valid:
		return "channel deleted", nil
	case err == nil && !on && d.Purpose != "test":
		return "channel disabled", nil
	}
	return "", err
}

type Result struct {
	Outcome string // sent, retry, failed
	Err     string
	Status  int
	Retry   time.Time
	Warning string
}

// statKey names the counter of final results; "" means the delivery is not counted.
func statKey(d Delivery) (result, errs string) {
	switch {
	case d.Purpose == "statement" || d.Purpose == "test" && d.ChannelID == nil:
		kind := d.Trigger
		return "email:" + kind + ":%s", "emailerr"
	case d.Purpose == "notification":
		return "notif:" + d.Type + ":%s", "notiferr:" + d.Type
	}
	return "", ""
}

func bump(ctx context.Context, tx *sql.Tx, key string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO delivery_stats(key,n) VALUES(?,1) ON CONFLICT(key) DO UPDATE SET n=n+1`, key)
	return err
}

// Finish records the outcome of an attempt; a delivery that fails for good raises delivery.failed.
func (s *Store) Finish(ctx context.Context, id int64, r Result) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		d, err := scanDelivery(tx.QueryRowContext(ctx, `SELECT `+delCols+` FROM deliveries WHERE id=?`, id))
		if err != nil {
			return err
		}
		now := s.Now()
		var cancelled bool
		if d.StatementID != nil {
			_ = tx.QueryRowContext(ctx, `SELECT cancelled_at IS NOT NULL FROM statements WHERE id=?`, *d.StatementID).Scan(&cancelled)
		}
		if cancelled { // the statement was cancelled while this was in flight
			switch r.Outcome {
			case "sent":
				r.Warning = strings.TrimSpace("The statement was cancelled while this email was being sent. " + r.Warning)
			case "retry", "failed":
				r.Outcome, r.Err = "dismissed", "statement cancelled"
			}
		}
		if gone, err := channelGone(ctx, tx, d); err != nil {
			return err
		} else if gone != "" && (r.Outcome == "retry" || r.Outcome == "failed") { // nothing leaves for a deleted or disabled channel, and nobody is told it failed
			r.Outcome, r.Err = "dismissed", gone
		}
		res, errs := statKey(d)
		if r.Outcome != "sent" && errs != "" {
			if err := bump(ctx, tx, errs); err != nil {
				return err
			}
		}
		var stale bool
		_ = tx.QueryRowContext(ctx, `SELECT stale FROM deliveries WHERE id=?`, id).Scan(&stale)
		if stale { // it went out (or not) with a payment state that is out of date: any further attempt renders again
			if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET stale=0,subject=CASE WHEN ?='sent' THEN subject ELSE '' END,body=CASE WHEN ?='sent' THEN body ELSE '' END WHERE id=?`, r.Outcome, r.Outcome, id); err != nil {
				return err
			}
		}
		switch r.Outcome {
		case "sent":
			_, err = tx.ExecContext(ctx, `UPDATE deliveries SET state='sent',sent_at=?,last_error='',http_status=?,warning=? WHERE id=?`, ts(now), r.Status, r.Warning, id)
		case "dismissed":
			_, err = tx.ExecContext(ctx, `UPDATE deliveries SET state='dismissed',last_error=? WHERE id=?`, r.Err, id)
		case "unknown": // the server may have taken the message: shown for a decision, never sent again by itself
			_, err = tx.ExecContext(ctx, `UPDATE deliveries SET state='unknown',last_error=? WHERE id=?`, r.Err, id)
		case "retry":
			_, err = tx.ExecContext(ctx, `UPDATE deliveries SET state='pending',next_attempt_at=?,last_error=?,http_status=? WHERE id=?`, ts(r.Retry), r.Err, r.Status, id)
		default:
			_, err = tx.ExecContext(ctx, `UPDATE deliveries SET state='failed',last_error=?,http_status=? WHERE id=?`, r.Err, r.Status, id)
		}
		if err != nil {
			return err
		}
		if (r.Outcome == "sent" || r.Outcome == "failed") && res != "" {
			if err := bump(ctx, tx, fmt.Sprintf(res, r.Outcome)); err != nil {
				return err
			}
		}
		if r.Outcome == "failed" {
			return s.raiseFailed(ctx, tx, d, r.Err)
		}
		return nil
	})
}

// raiseFailed emits delivery.failed, never for tests and never for its own deliveries.
func (s *Store) raiseFailed(ctx context.Context, tx dbq, d Delivery, errText string) error {
	if d.Purpose == "test" || d.EventType == "delivery.failed" {
		return nil
	}
	return emit(ctx, tx, s.Now(), Event{Type: "delivery.failed", Detail: map[string]any{"delivery_id": d.ID, "channel_type": d.Type, "channel_id": d.ChannelID, "channel": d.ChannelName,
		"purpose": d.Purpose, "event_type": d.EventType, "error": errText}}, "", 0)
}

// DeliveryLife is how long a queued delivery is kept trying.
const DeliveryLife = 24 * time.Hour

// Expire drops notifications that waited longer than 24 h and gives up on old statement emails.
func (s *Store) Expire(ctx context.Context) (int, error) {
	n := 0
	err := s.tx(ctx, func(tx *sql.Tx) error {
		old, err := collect(scanDelivery)(tx.QueryContext(ctx, `SELECT `+delCols+` FROM deliveries WHERE state='pending' AND created_at<?`, ts(s.Now().Add(-DeliveryLife))))
		if err != nil {
			return err
		}
		for _, d := range old {
			n++
			if d.Purpose == "notification" || d.Purpose == "test" {
				if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='expired',last_error='older than 24 hours' WHERE id=?`, d.ID); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='failed',last_error=? WHERE id=?`, "gave up after 24 hours: "+d.LastError, d.ID); err != nil {
				return err
			}
			if res, errs := statKey(d); res != "" {
				if err := bump(ctx, tx, fmt.Sprintf(res, "failed")); err != nil {
					return err
				}
				_ = errs
			}
			if err := s.raiseFailed(ctx, tx, d, "gave up after 24 hours"); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// RecoverSending runs at start: an email caught mid-send may or may not have left, so it is shown for a decision;
// a webhook carries a delivery id for deduplication and is simply tried again.
func (s *Store) RecoverSending(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r := &run{ctx: ctx, tx: tx}
		r.x(`UPDATE deliveries SET subject='',body='',stale=0 WHERE state='sending' AND stale=1`) // the text went out while the statement changed: the retry renders it again
		r.x(`UPDATE deliveries SET state='unknown',last_error='Interrupted while sending, please check whether it arrived' WHERE state='sending' AND type='email'`)
		r.x(`UPDATE deliveries SET state='pending',next_attempt_at=? WHERE state='sending' AND type='webhook'`, ts(s.Now()))
		return r.err
	})
}

func (s *Store) GetDelivery(ctx context.Context, id int64) (Delivery, error) {
	d, err := scanDelivery(s.r.QueryRowContext(ctx, `SELECT `+delCols+` FROM deliveries WHERE id=?`, id))
	return d, notFound(err)
}

type DeliveryFilter struct {
	Scope     string // "email" (statement emails and email tests) or "notify" (notifications and channel tests); empty: all
	Purpose   string
	ChannelID int64
	State     string
	Limit     int
}

// ListDeliveries returns the newest deliveries; failed and unknown ones are always included, whatever the limit,
// because they are open work.
func (s *Store) ListDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, error) {
	cond, args := []string{"1=1"}, []any{}
	switch f.Scope {
	case "email":
		cond = append(cond, `(purpose='statement' OR purpose='test' AND channel_id IS NULL)`)
	case "notify":
		cond = append(cond, `(purpose='notification' OR purpose='test' AND channel_id IS NOT NULL)`)
	}
	if f.Purpose != "" {
		cond, args = append(cond, `purpose=?`), append(args, f.Purpose)
	}
	if f.ChannelID > 0 {
		cond, args = append(cond, `channel_id=?`), append(args, f.ChannelID)
	}
	if f.State != "" {
		cond, args = append(cond, `state=?`), append(args, f.State)
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	w := strings.Join(cond, " AND ")
	q := `SELECT ` + delCols + ` FROM deliveries WHERE ` + w + ` AND (state IN ('failed','unknown') OR id IN (SELECT id FROM deliveries WHERE ` + w + ` ORDER BY id DESC LIMIT ?)) ORDER BY id DESC`
	return collect(scanDelivery)(s.r.QueryContext(ctx, q, append(append(append([]any{}, args...), args...), f.Limit)...))
}

// Retry puts a failed, unknown or expired delivery back on the queue.
func (s *Store) Retry(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var cancelled, ready bool
		if err := tx.QueryRowContext(ctx, `SELECT st.cancelled_at IS NOT NULL,d.body<>'' OR (d.purpose='statement' AND st.id IS NOT NULL)
            FROM deliveries d LEFT JOIN statements st ON st.id=d.statement_id WHERE d.id=?`, id).Scan(&cancelled, &ready); err != nil {
			return notFound(err)
		}
		if cancelled {
			return Conflict("The statement of this email is cancelled")
		}
		if !ready {
			return Conflict("The message was never rendered, render it again first")
		}
		r, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='pending',attempts=0,next_attempt_at=?,created_at=?,last_error='' WHERE id=? AND state IN ('failed','unknown','expired')`, ts(s.Now()), ts(s.Now()), id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return Conflict("Only failed, unknown or expired deliveries can be retried")
		}
		return audit(ctx, tx, s.Now(), "delivery", id, "retry", nil)
	})
}

// UpdateRendered stores the result of rendering a delivery again (failed, or claimed without a body).
func (s *Store) UpdateRendered(ctx context.Context, d *Delivery) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := d.checkStatement(ctx, tx); err != nil {
			return err
		}
		r, err := tx.ExecContext(ctx, `UPDATE deliveries SET subject=?,body=?,content_type=?,last_error='' WHERE id=? AND state IN ('failed','unknown','expired','sending')`, d.Subject, d.Body, d.ContentType, d.ID)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return Conflict("Only failed, unknown or expired deliveries can be rendered again")
		}
		return nil
	})
}

// GetEvent returns a recorded event by its id.
func (s *Store) GetEvent(ctx context.Context, id string) (Event, error) {
	var data string
	var pid int64
	if err := s.r.QueryRowContext(ctx, `SELECT data,person_id FROM events WHERE id=?`, id).Scan(&data, &pid); err != nil {
		return Event{}, notFound(err)
	}
	var e Event
	if err := json.Unmarshal([]byte(data), &e); err != nil {
		return e, err
	}
	e.PersonID = pid
	return e, nil
}

// Dismiss clears a delivery from the attention list without sending it.
func (s *Store) Dismiss(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='dismissed' WHERE id=? AND state IN ('failed','unknown','expired','pending')`, id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return Conflict("This delivery cannot be dismissed")
		}
		return audit(ctx, tx, s.Now(), "delivery", id, "dismiss", nil)
	})
}

// Stats holds the counters that metrics are made of; everything comes from the database.
type Stats struct {
	Final           map[string]int64 // "email:scheduled:sent", "notif:webhook:failed"
	EmailUnresolved map[string]int64 // pending, failed, unknown (statement emails)
	NotifUnresolved map[string]int64 // email, webhook (pending, failed, unknown)
	LastEmailSent   *time.Time
}

func (s *Store) Stats(ctx context.Context) (Stats, error) {
	st := Stats{Final: map[string]int64{}, EmailUnresolved: map[string]int64{}, NotifUnresolved: map[string]int64{}}
	pairs, err := collect(func(r scanner) (x [2]any, err error) {
		var k string
		var n int64
		err = r.Scan(&k, &n)
		return [2]any{k, n}, err
	})(s.r.QueryContext(ctx, `SELECT key,n FROM delivery_stats`))
	if err != nil {
		return st, err
	}
	for _, x := range pairs {
		st.Final[x[0].(string)] = x[1].(int64)
	}
	type grp struct {
		p, t, state string
		n           int64
	}
	groups, err := collect(func(r scanner) (g grp, err error) { err = r.Scan(&g.p, &g.t, &g.state, &g.n); return })(s.r.QueryContext(ctx, `SELECT purpose,type,CASE WHEN state='sending' THEN 'pending' ELSE state END,count(*) FROM deliveries
		WHERE state IN ('pending','sending','failed','unknown') AND purpose IN ('statement','notification') GROUP BY 1,2,3`))
	if err != nil {
		return st, err
	}
	for _, g := range groups {
		if g.p == "statement" {
			st.EmailUnresolved[g.state] += g.n
		} else {
			st.NotifUnresolved[g.t] += g.n
		}
	}
	var last sql.NullString
	_ = s.r.QueryRowContext(ctx, `SELECT MAX(sent_at) FROM deliveries WHERE state='sent' AND (purpose='statement' OR purpose='test' AND channel_id IS NULL)`).Scan(&last)
	st.LastEmailSent = ptp(last)
	return st, nil
}

// PruneNotify deletes finished deliveries and dispatched events older than the cut.
func (s *Store) PruneNotify(ctx context.Context, cut time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r := &run{ctx: ctx, tx: tx}
		r.x(`DELETE FROM events WHERE dispatched=1 AND recorded_at<? AND id NOT IN (SELECT event_id FROM deliveries WHERE state IN ('pending','sending','failed','unknown','expired'))`, ts(cut))
		r.x(`DELETE FROM deliveries WHERE state IN ('sent','dismissed','expired') AND created_at<?`, ts(cut))
		return r.err
	})
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, bool) {
	var v string
	err := s.r.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	return v, err == nil
}

// Flag reads a setting that holds true.
func (s *Store) Flag(ctx context.Context, key string) bool {
	v, _ := s.GetSetting(ctx, key)
	return v == "true"
}

func (s *Store) SetSettings(ctx context.Context, kv map[string]string, auditAs string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r := &run{ctx: ctx, tx: tx}
		for k, v := range kv {
			r.x(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v)
		}
		if r.err != nil {
			return r.err
		}
		if auditAs != "" {
			keys := make([]string, 0, len(kv))
			for k := range kv {
				keys = append(keys, k)
			}
			return audit(ctx, tx, s.Now(), "settings", auditAs, "update", keys)
		}
		return nil
	})
}

// DeleteSettings removes the keys and records it in one transaction.
func (s *Store) DeleteSettings(ctx context.Context, auditAs string, keys ...string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, k := range keys {
			if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, k); err != nil {
				return err
			}
		}
		return audit(ctx, tx, s.Now(), "settings", auditAs, "reset", nil)
	})
}

// NoteOffline records that a charger has been unreachable long enough to tell someone (once per outage).
func (s *Store) NoteOffline(ctx context.Context, cp string, minutes int) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE charge_points SET offline_notified=1 WHERE id=? AND offline_notified=0`, cp)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return nil
		}
		return emit(ctx, tx, s.Now(), Event{Type: "charge_point.offline", ChargePoint: cp, Detail: map[string]any{"minutes": minutes}}, "", 0)
	})
}

// NoteOnline sends charge_point.online only if the offline event went out.
func (s *Store) NoteOnline(ctx context.Context, cp string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE charge_points SET offline_notified=0 WHERE id=? AND offline_notified=1`, cp)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return nil
		}
		return emit(ctx, tx, s.Now(), Event{Type: "charge_point.online", ChargePoint: cp}, "", 0)
	})
}

func (s *Store) OfflineNotified(ctx context.Context) (map[string]bool, error) {
	type kv struct {
		id string
		n  bool
	}
	l, err := collect(func(r scanner) (x kv, err error) { err = r.Scan(&x.id, &x.n); return })(s.r.QueryContext(ctx, `SELECT id,offline_notified FROM charge_points`))
	out := map[string]bool{}
	for _, x := range l {
		out[x.id] = x.n
	}
	return out, err
}

// ChannelConfig is stored as JSON; secrets stay in the database and are never returned by the API.
type ChannelConfig struct {
	To          []string          `json:"to,omitempty"`
	BCC         []string          `json:"bcc,omitempty"`
	Subject     string            `json:"subject,omitempty"`
	Body        string            `json:"body,omitempty"`
	URL         string            `json:"url,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Secret      string            `json:"secret,omitempty"`
}

type Channel struct {
	ID        int64         `json:"id"`
	Name      string        `json:"name"`
	Enabled   bool          `json:"enabled"`
	Type      string        `json:"type"`
	Events    []string      `json:"events"`
	PersonIDs []int64       `json:"person_ids"`
	CPIDs     []string      `json:"cp_ids"`
	Config    ChannelConfig `json:"-"`
	CreatedAt time.Time     `json:"created_at"`
}

func scanChannel(r interface{ Scan(...any) error }) (Channel, error) {
	var c Channel
	var ev, pe, cp, cfg, cr string
	err := r.Scan(&c.ID, &c.Name, &c.Enabled, &c.Type, &ev, &pe, &cp, &cfg, &cr)
	_ = json.Unmarshal([]byte(ev), &c.Events)
	_ = json.Unmarshal([]byte(pe), &c.PersonIDs)
	_ = json.Unmarshal([]byte(cp), &c.CPIDs)
	_ = json.Unmarshal([]byte(cfg), &c.Config)
	c.CreatedAt = pt(cr)
	if c.Events == nil {
		c.Events = []string{}
	}
	if c.PersonIDs == nil {
		c.PersonIDs = []int64{}
	}
	if c.CPIDs == nil {
		c.CPIDs = []string{}
	}
	return c, err
}

const chCols = `id,name,enabled,type,events,person_ids,cp_ids,config,created_at`

func (s *Store) ListChannels(ctx context.Context) ([]Channel, error) {
	return collect(scanChannel)(s.r.QueryContext(ctx, `SELECT `+chCols+` FROM channels WHERE deleted_at IS NULL ORDER BY name`))
}

func (s *Store) GetChannel(ctx context.Context, id int64) (Channel, error) {
	c, err := scanChannel(s.r.QueryRowContext(ctx, `SELECT `+chCols+` FROM channels WHERE id=? AND deleted_at IS NULL`, id))
	return c, notFound(err)
}

// SaveChannel inserts (ID 0) or replaces a channel.
func (s *Store) SaveChannel(ctx context.Context, c Channel) (int64, error) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return 0, Bad("Name is required")
	}
	ev, _ := json.Marshal(c.Events)
	pe, _ := json.Marshal(c.PersonIDs)
	cp, _ := json.Marshal(c.CPIDs)
	cfg, _ := json.Marshal(c.Config)
	id := c.ID
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			r, err := tx.ExecContext(ctx, `INSERT INTO channels(name,enabled,type,events,person_ids,cp_ids,config,created_at) VALUES(?,?,?,?,?,?,?,?)`,
				c.Name, c.Enabled, c.Type, string(ev), string(pe), string(cp), string(cfg), ts(s.Now()))
			if err != nil {
				return err
			}
			id, _ = r.LastInsertId()
			return audit(ctx, tx, s.Now(), "channel", id, "create", map[string]any{"name": c.Name, "type": c.Type})
		}
		// type and destination are fixed for the life of a channel, so credentials and queued payloads never move to another server
		var oldType, oldCfg string
		if err := tx.QueryRowContext(ctx, `SELECT type,config FROM channels WHERE id=? AND deleted_at IS NULL`, id).Scan(&oldType, &oldCfg); err != nil {
			return notFound(err)
		}
		var old ChannelConfig
		_ = json.Unmarshal([]byte(oldCfg), &old)
		if c.Type != oldType || c.Type == "webhook" && Origin(old.URL) != Origin(c.Config.URL) {
			return Bad("The type and the server of a channel cannot be changed, create a new channel")
		}
		r, err := tx.ExecContext(ctx, `UPDATE channels SET name=?,enabled=?,events=?,person_ids=?,cp_ids=?,config=? WHERE id=? AND deleted_at IS NULL`, c.Name, c.Enabled, string(ev), string(pe), string(cp), string(cfg), id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if !c.Enabled { // switching a channel off stops what is queued for it, like deleting it does
			if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='dismissed',last_error='channel disabled' WHERE channel_id=? AND purpose='notification' AND state IN ('pending','failed','unknown')`, id); err != nil {
				return err
			}
		}
		return audit(ctx, tx, s.Now(), "channel", id, "update", map[string]any{"name": c.Name, "enabled": c.Enabled})
	})
	if isUnique(err) {
		return 0, Conflict("A channel named %q already exists", c.Name)
	}
	return id, err
}

func (s *Store) DeleteChannel(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE channels SET deleted_at=? WHERE id=? AND deleted_at IS NULL`, ts(s.Now()), id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='dismissed' WHERE channel_id=? AND state IN ('pending','failed','unknown')`, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "channel", id, "delete", nil)
	})
}

// EmailRecipient is a person who wants the monthly email.
type EmailRecipient struct {
	PersonID int64
	Name     string
	Email    string
}

func (s *Store) EmailRecipients(ctx context.Context, period string) ([]EmailRecipient, error) {
	return collect(func(r scanner) (e EmailRecipient, err error) {
		err = r.Scan(&e.PersonID, &e.Name, &e.Email)
		return
	})(s.r.QueryContext(ctx, `SELECT id,name,email FROM people WHERE monthly_email=1 AND email<>'' AND archived_at IS NULL
        AND NOT EXISTS (SELECT 1 FROM deliveries WHERE purpose='statement' AND trigger='scheduled' AND person_id=people.id AND period=?)
        ORDER BY name,id`, period))
}

// PersonEmail returns name and address of a person.
func (s *Store) PersonEmail(ctx context.Context, id int64) (name, email string, err error) {
	err = s.r.QueryRowContext(ctx, `SELECT name,email FROM people WHERE id=?`, id).Scan(&name, &email)
	return name, email, notFound(err)
}

// Origin is scheme, host and port of a URL; credentials belong to one origin.
func Origin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
}
