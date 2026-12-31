package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type StatementItem struct {
	SessionID    int64      `json:"session_id"`
	StartedAt    time.Time  `json:"started_at"`
	StoppedAt    *time.Time `json:"stopped_at"`
	MeterStartWh *int64     `json:"meter_start_wh"`
	MeterStopWh  *int64     `json:"meter_stop_wh"`
	EnergyWh     int64      `json:"energy_wh"`
	PriceE4      int64      `json:"price_e4"`
	AmountCents  int64      `json:"amount_cents"`
	CardLabel    string     `json:"card_label"`
	CPName       string     `json:"charge_point_name"`
	LateWh       *int64     `json:"late_energy_wh,omitempty"` // arrived after billing (before corrections), applied if the statement is cancelled
	RawWh        int64      `json:"-"`
	CPID         string     `json:"-"` // of the session; the name is the one at billing time
}

type Statement struct {
	ID          int64           `json:"id"`
	Number      string          `json:"number"`
	PersonID    int64           `json:"person_id"`
	PersonName  string          `json:"person_name"`
	Details     string          `json:"person_details"` // the name and these are the ones at billing time
	PeriodEnd   string          `json:"period_end"`
	CreatedAt   time.Time       `json:"created_at"`
	PaidAt      *time.Time      `json:"paid_at"`
	CancelledAt *time.Time      `json:"cancelled_at"`
	Status      string          `json:"status"` // open, paid, cancelled
	TotalWh     int64           `json:"total_wh"`
	TotalCents  int64           `json:"total_cents"`
	Count       int             `json:"count"`
	RecordOnly  bool            `json:"record_only"` // the person's setting as it is now
	Items       []StatementItem `json:"items,omitempty"`
	Skipped     int             `json:"-"` // sessions left out at creation (review or no price)
}

type Preview struct {
	PersonID        int64           `json:"person_id"`
	PersonName      string          `json:"person_name"`
	Details         string          `json:"-"`
	PeriodEnd       string          `json:"period_end"`
	Items           []StatementItem `json:"items"`
	TotalWh         int64           `json:"total_wh"`
	TotalCents      int64           `json:"total_cents"`
	ExcludedReview  int             `json:"excluded_review"`
	ExcludedNoPrice int             `json:"excluded_no_price"`
	Hash            string          `json:"hash"` // identifies exactly these lines; creating with it fails if they changed
}

// candidates lists what a statement for the person could take, oldest first, from the cached values.
func (s *Store) candidates(ctx context.Context, q dbq, person int64, end string) (Preview, error) {
	var p Preview
	p.PersonID, p.PeriodEnd, p.Items = person, end, []StatementItem{}
	if err := q.QueryRowContext(ctx, `SELECT name,statement_details FROM people WHERE id=?`, person).Scan(&p.PersonName, &p.Details); err != nil {
		return p, Bad("Unknown person")
	}
	d, err := time.ParseInLocation("2006-01-02", end, s.Loc)
	if err != nil {
		return p, Bad("Invalid end date")
	}
	to := d.AddDate(0, 0, 1).UTC()
	no := false
	list, err := s.sessionsQ(ctx, q, SessionFilter{Person: person, To: &to, Billed: &no})
	if err != nil {
		return p, err
	}
	for i := len(list) - 1; i >= 0; i-- {
		x := list[i]
		switch {
		case x.State == "active" || x.Ignored:
		case !x.Billable() && (x.NeedsReview || x.MeterStartWh == nil || x.MeterStopWh == nil):
			p.ExcludedReview++
		case !x.Billable():
			p.ExcludedNoPrice++
		default:
			p.Items = append(p.Items, StatementItem{x.ID, x.StartedAt, x.StoppedAt, x.MeterStartWh, x.MeterStopWh, x.EnergyWh, *x.PriceE4, *x.AmountCents, x.CardLabel, x.CPName, x.LateEnergyWh, x.RawWh, x.CP})
		}
	}
	return p, nil
}

type prepared struct {
	Preview
	id     int64
	number string
	now    time.Time
}

// prepare is the one place that decides what a statement takes: it inserts the statement and freezes the lines one by one,
// oldest first, each judged against everything frozen before it. A preview runs it and rolls back, so it shows what creating
// would take.
func (s *Store) prepare(ctx context.Context, tx *sql.Tx, person int64, end string) (prepared, error) {
	x := prepared{now: s.Now()}
	cps := map[string]bool{}
	p, err := s.candidates(ctx, tx, person, end)
	if err != nil {
		return x, err
	}
	year := x.now.In(s.Loc).Year()
	var next int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(CAST(substr(number,6) AS INTEGER)),0)+1 FROM statements WHERE number LIKE ?`, fmt.Sprintf("%d-%%", year)).Scan(&next); err != nil {
		return x, err
	}
	x.number = fmt.Sprintf("%d-%03d", year, next)
	r, err := tx.ExecContext(ctx, `INSERT INTO statements(number,person_id,person_name,person_details,period_end,created_at,total_wh,total_cents,item_count) VALUES(?,?,?,?,?,?,0,0,0)`,
		x.number, person, p.PersonName, p.Details, end, ts(x.now))
	if err != nil {
		return x, err
	}
	x.id, _ = r.LastInsertId()
	items := p.Items
	p.Items = []StatementItem{}
	for _, it := range items {
		f, _, err := s.loadFacts(ctx, tx, it.SessionID)
		if err != nil {
			return x, err
		}
		if d := derive(f); d.Review != "" || d.Overlap {
			p.ExcludedReview++
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET statement_id=? WHERE id=?`, x.id, it.SessionID); err != nil {
			return x, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO statement_items(statement_id,session_id,started_at,stopped_at,meter_start_wh,meter_stop_wh,energy_wh,raw_wh,price_e4,amount_cents,card_label,cp_name) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			x.id, it.SessionID, ts(it.StartedAt), nts(it.StoppedAt), it.MeterStartWh, it.MeterStopWh, it.EnergyWh, it.RawWh, it.PriceE4, it.AmountCents, it.CardLabel, it.CPName); err != nil {
			return x, err
		}
		p.Items = append(p.Items, it)
		p.TotalWh += it.EnergyWh
		p.TotalCents += it.AmountCents
		var cp string
		if err := tx.QueryRowContext(ctx, `SELECT cp_id FROM sessions WHERE id=?`, it.SessionID).Scan(&cp); err != nil {
			return x, err
		}
		cps[cp] = true
	}
	if _, err := tx.ExecContext(ctx, `UPDATE statements SET total_wh=?,total_cents=?,item_count=? WHERE id=?`, p.TotalWh, p.TotalCents, len(p.Items), x.id); err != nil {
		return x, err
	}
	// the hash covers the complete lines as they are frozen: times, readings, labels, prices, amounts
	b, _ := json.Marshal([]any{p.PersonID, p.PersonName, p.PeriodEnd, p.Items, p.TotalWh, p.TotalCents})
	sum := sha256.Sum256(b)
	p.Hash = hex.EncodeToString(sum[:16])
	for cp := range cps { // what is left now has new billed neighbours
		if err := s.deriveOpen(ctx, tx, cp, 0); err != nil {
			return x, err
		}
	}
	x.Preview = p
	return x, nil
}

var errPreviewOnly = errors.New("preview only")

// PreviewStatement shows what CreateStatement would take now: it runs the same code and rolls it back.
func (s *Store) PreviewStatement(ctx context.Context, person int64, end string) (Preview, error) {
	ps, err := s.PreviewStatements(ctx, []int64{person}, end)
	if err != nil {
		return Preview{}, err
	}
	return ps[0], nil
}

// PreviewStatements keeps earlier recipients' provisional lines frozen until the whole run rolls back.
func (s *Store) PreviewStatements(ctx context.Context, people []int64, end string) ([]Preview, error) {
	var out []Preview
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, person := range people {
			x, err := s.prepare(ctx, tx, person, end)
			if err != nil {
				return err
			}
			out = append(out, x.Preview)
		}
		return errPreviewOnly
	})
	if errors.Is(err, errPreviewOnly) {
		return out, nil
	}
	return nil, err
}

// CreateStatement freezes all eligible sessions of a person in one transaction. A non-empty hash is the one of the
// preview the user looked at: if the lines would differ now, nothing is created.
func (s *Store) CreateStatement(ctx context.Context, person int64, end, hash string) (Statement, error) {
	return s.CreateStatementWith(ctx, person, end, hash, nil)
}

// CreateStatementWith also runs after() in the same transaction, e.g. to queue its email.
func (s *Store) CreateStatementWith(ctx context.Context, person int64, end, hash string, after func(tx *sql.Tx, st Statement) error) (Statement, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		x, err := s.prepare(ctx, tx, person, end)
		if err != nil {
			return err
		}
		p := x.Preview
		if len(p.Items) == 0 {
			return Conflict("There are no sessions to bill")
		}
		if hash != "" && hash != p.Hash {
			return Conflict("The sessions changed since the preview, please preview again")
		}
		id = x.id
		if err := audit(ctx, tx, x.now, "statement", id, "create", map[string]any{"number": x.number, "person_id": person, "period_end": end, "count": len(p.Items), "total_cents": p.TotalCents}); err != nil {
			return err
		}
		if err := emit(ctx, tx, x.now, Event{Type: "statement.created", Person: p.PersonName, PersonID: person,
			Detail: map[string]any{"number": x.number, "statement_id": id, "total_cents": p.TotalCents, "total": fmt.Sprintf("%.2f", float64(p.TotalCents)/100), "sessions": len(p.Items), "period_end": end}}, "", 0); err != nil {
			return err
		}
		if after != nil {
			var rec bool
			if err := tx.QueryRowContext(ctx, `SELECT `+recordOnly+` FROM statements WHERE id=?`, id).Scan(&rec); err != nil {
				return err
			}
			return after(tx, Statement{ID: id, Number: x.number, PersonID: person, PersonName: p.PersonName, Details: p.Details, PeriodEnd: end, CreatedAt: x.now, Status: "open",
				TotalWh: p.TotalWh, TotalCents: p.TotalCents, Count: len(p.Items), RecordOnly: rec, Items: p.Items, Skipped: p.ExcludedReview + p.ExcludedNoPrice})
		}
		return nil
	})
	if err != nil {
		return Statement{}, err
	}
	return s.GetStatement(ctx, id)
}

const recordOnly = `COALESCE((SELECT record_only FROM people WHERE people.id=statements.person_id),0)`
const stmtCols = `id,number,person_id,person_name,person_details,period_end,created_at,paid_at,cancelled_at,total_wh,total_cents,item_count,` + recordOnly

func scanStatement(r interface{ Scan(...any) error }) (Statement, error) {
	var x Statement
	var cr string
	var paid, canc sql.NullString
	err := r.Scan(&x.ID, &x.Number, &x.PersonID, &x.PersonName, &x.Details, &x.PeriodEnd, &cr, &paid, &canc, &x.TotalWh, &x.TotalCents, &x.Count, &x.RecordOnly)
	x.CreatedAt, x.PaidAt, x.CancelledAt = pt(cr), ptp(paid), ptp(canc)
	switch {
	case x.CancelledAt != nil:
		x.Status = "cancelled"
	case x.PaidAt != nil:
		x.Status = "paid"
	default:
		x.Status = "open"
	}
	return x, err
}

func (s *Store) ListStatements(ctx context.Context, person int64) ([]Statement, error) {
	q, args := `SELECT `+stmtCols+` FROM statements`, []any{}
	if person > 0 {
		q, args = q+` WHERE person_id=?`, append(args, person)
	}
	return collect(scanStatement)(s.r.QueryContext(ctx, q+` ORDER BY id DESC`, args...))
}

func (s *Store) GetStatement(ctx context.Context, id int64) (Statement, error) {
	x, err := scanStatement(s.r.QueryRowContext(ctx, `SELECT `+stmtCols+` FROM statements WHERE id=?`, id))
	if err != nil {
		return x, notFound(err)
	}
	rows, err := s.r.QueryContext(ctx, `SELECT si.session_id,si.started_at,si.stopped_at,si.meter_start_wh,si.meter_stop_wh,si.energy_wh,si.price_e4,si.amount_cents,si.card_label,si.cp_name,(SELECT s.raw_wh-si.raw_wh FROM sessions s WHERE s.id=si.session_id AND s.statement_id=si.statement_id AND s.raw_wh<>si.raw_wh),COALESCE((SELECT s.cp_id FROM sessions s WHERE s.id=si.session_id),'') FROM statement_items si WHERE si.statement_id=? ORDER BY si.started_at,si.session_id`, id)
	x.Items, err = collect(func(r scanner) (it StatementItem, err error) {
		var st string
		var sp sql.NullString
		var a, b, lw sql.NullInt64
		err = r.Scan(&it.SessionID, &st, &sp, &a, &b, &it.EnergyWh, &it.PriceE4, &it.AmountCents, &it.CardLabel, &it.CPName, &lw, &it.CPID)
		it.StartedAt, it.StoppedAt, it.MeterStartWh, it.MeterStopWh, it.LateWh = pt(st), ptp(sp), nullInt(a), nullInt(b), nullInt(lw)
		return
	})(rows, err)
	return x, err
}

// SetPaid marks a statement paid or unpaid.
func (s *Store) SetPaid(ctx context.Context, id int64, paid bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var canc sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT cancelled_at FROM statements WHERE id=?`, id).Scan(&canc); err != nil {
			return notFound(err)
		}
		if canc.Valid {
			return Conflict("The statement is cancelled")
		}
		var v any
		act := "unpaid"
		if paid {
			v, act = ts(s.Now()), "paid"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE statements SET paid_at=? WHERE id=?`, v, id); err != nil {
			return err
		}
		// an email that did not leave yet must show the state of now: it is rendered again when it is sent. The one being sent
		// right now may go out as it is, but its retry must not.
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET subject='',body='' WHERE statement_id=? AND state IN ('pending','failed','unknown','expired')`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET stale=1 WHERE statement_id=? AND state='sending'`, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "statement", id, act, nil)
	})
}

// CancelStatement keeps the statement and frees its sessions for a new one.
func (s *Store) CancelStatement(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var canc sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT cancelled_at FROM statements WHERE id=?`, id).Scan(&canc); err != nil {
			return notFound(err)
		}
		if canc.Valid {
			return Conflict("The statement is already cancelled")
		}
		r := &run{ctx: ctx, tx: tx}
		r.x(`UPDATE statements SET cancelled_at=? WHERE id=?`, ts(s.Now()), id)
		// energy that arrived after billing stays on the freed sessions (they are derived) and sends them to review
		r.x(`UPDATE sessions SET late=1 WHERE statement_id=? AND raw_wh<>(SELECT raw_wh FROM statement_items WHERE statement_id=? AND session_id=sessions.id)`, id, id)
		freed, err := ids(ctx, tx, `SELECT id FROM sessions WHERE statement_id=?`, id)
		if r.err != nil || err != nil {
			return errors.Join(r.err, err)
		}
		cps, err := collect(func(r scanner) (cp string, err error) { err = r.Scan(&cp); return })(tx.QueryContext(ctx, `SELECT DISTINCT cp_id FROM sessions WHERE statement_id=?`, id))
		if err != nil {
			return err
		}
		r.x(`UPDATE sessions SET statement_id=NULL WHERE statement_id=?`, id)
		// emails of this statement that did not leave yet must not go out; one that is being sent right now is flagged
		r.x(`UPDATE deliveries SET state='dismissed',last_error='statement cancelled' WHERE statement_id=? AND state IN ('pending','failed','unknown')`, id)
		r.x(`UPDATE deliveries SET warning='The statement was cancelled while this email was being sent' WHERE statement_id=? AND state='sending'`, id)
		if r.err != nil {
			return r.err
		}
		for _, i := range freed {
			if _, err := s.rederive(ctx, tx, i); err != nil {
				return err
			}
		}
		for _, cp := range cps { // the others were judged against the frozen lines
			if err := s.deriveOpen(ctx, tx, cp, 0); err != nil {
				return err
			}
		}
		now := s.Now()
		return audit(ctx, tx, now, "statement", id, "cancel", nil)
	})
}
