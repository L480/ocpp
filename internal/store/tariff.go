package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"time"
)

// Rate is the price of a dynamic tariff for [Start, End) in 1/10000 of the currency per kWh. It may be negative.
type Rate struct {
	Start, End time.Time
	E4         int64
}

func (r Rate) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Start   time.Time `json:"start"`
		End     time.Time `json:"end"`
		Value   float64   `json:"value"`
		PriceE4 int64     `json:"price_e4"`
	}{r.Start, r.End, float64(r.E4) / 10000, r.E4})
}

const (
	maxRates    = 1000
	maxRateSpan = 31 * 24 * time.Hour
	rateMin     = -10.0 // per kWh in the main unit of the currency
	rateMax     = 1000.0
)

func scanRate(r scanner) (x Rate, err error) {
	var a, b string
	err = r.Scan(&a, &b, &x.E4)
	x.Start, x.End = pt(a), pt(b)
	return
}

func loadRates(ctx context.Context, q dbq, from, to time.Time) ([]Rate, error) {
	return collect(scanRate)(q.QueryContext(ctx, `SELECT start_at,end_at,price_e4 FROM tariff WHERE start_at<=? AND end_at>? ORDER BY start_at`, ts(to), ts(from)))
}

// rateAt finds the rate that applies at unix second t in a sorted list.
func rateAt(rates []Rate, t int64) *Rate {
	i := sort.Search(len(rates), func(i int) bool { return rates[i].End.Unix() > t })
	if i < len(rates) && rates[i].Start.Unix() <= t {
		return &rates[i]
	}
	return nil
}

// RateAt is the rate that applies at t, nil if none is known.
func (s *Store) RateAt(ctx context.Context, t time.Time) (*Rate, error) {
	return rateNow(ctx, s.r, t)
}

func rateNow(ctx context.Context, q dbq, t time.Time) (*Rate, error) {
	l, err := loadRates(ctx, q, t, t)
	if err != nil {
		return nil, err
	}
	return rateAt(l, t.Unix()), nil
}

// TariffActive tells whether a dynamic price is in use.
func (s *Store) TariffActive(ctx context.Context) bool {
	v, ok := s.GetSetting(ctx, "tariff")
	return ok && v == "1"
}

type TariffState struct {
	Active  bool       `json:"active"`
	Current *Rate      `json:"current"`
	Until   *time.Time `json:"until"`
	Rates   []Rate     `json:"rates"`
}

// Tariff lists the rates from the one that applies at `from` (default now) up to `to`.
func (s *Store) Tariff(ctx context.Context, from, to *time.Time) (TariffState, error) {
	now := s.Now()
	st := TariffState{Active: s.TariffActive(ctx), Rates: []Rate{}}
	cur, err := rateNow(ctx, s.r, now)
	if err != nil {
		return st, err
	}
	st.Current = cur
	lo := now
	if from != nil {
		lo = *from
	} else if cur != nil {
		lo = cur.Start
	}
	hi := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	if to != nil {
		hi = *to
	}
	rows, err := collect(scanRate)(s.r.QueryContext(ctx, `SELECT start_at,end_at,price_e4 FROM tariff WHERE end_at>? AND start_at<? ORDER BY start_at LIMIT 10000`, ts(lo), ts(hi)))
	if err != nil {
		return st, err
	}
	st.Rates = rows
	var last sql.NullString
	if err := s.r.QueryRowContext(ctx, `SELECT MAX(end_at) FROM tariff`).Scan(&last); err != nil {
		return st, err
	}
	st.Until = ptp(last)
	return st, nil
}

// RateIn is one price as it was sent: the end is optional, the value is per kWh in the main unit of the currency.
type RateIn struct {
	Start time.Time
	End   *time.Time
	Value float64
}

type TariffPut struct {
	Changed int        `json:"changed"`
	Until   *time.Time `json:"until"`
}

type resolved struct {
	Rate
	n int // position in the request, for messages
}

// rateE4 converts per kWh to 1/10000 of the unit; the float product of 0.25075 is 2507.4999999999995, which must still round up.
func rateE4(v float64) int64 {
	return int64(math.Round(math.Round(v*1e10) / 1e6))
}

// resolveRates validates what was sent and returns it sorted, with every end filled in.
func resolveRates(in []RateIn) ([]resolved, error) {
	if len(in) == 0 || len(in) > maxRates {
		return nil, Bad("Send between 1 and %d rates", maxRates)
	}
	l := make([]resolved, len(in))
	for i, r := range in {
		if math.IsNaN(r.Value) || r.Value < rateMin || r.Value > rateMax {
			return nil, Bad("Rate %d: value must be between %v and %v per kWh", i+1, rateMin, rateMax)
		}
		l[i] = resolved{Rate{Start: r.Start.UTC().Truncate(time.Second), E4: rateE4(r.Value)}, i + 1}
		if r.End != nil {
			l[i].End = r.End.UTC().Truncate(time.Second)
		}
	}
	sort.SliceStable(l, func(i, j int) bool { return l[i].Start.Before(l[j].Start) })
	if len(l) == 1 && in[0].End == nil {
		return nil, Bad("Rate 1: end is missing and there is no other rate to take it from")
	}
	for i := range l {
		if in[l[i].n-1].End != nil {
			continue
		}
		switch {
		case i+1 < len(l):
			l[i].End = l[i+1].Start
		default:
			l[i].End = l[i].Start.Add(l[i-1].End.Sub(l[i-1].Start))
		}
	}
	for i, r := range l {
		switch {
		case !r.End.After(r.Start):
			return nil, Bad("Rate %d: end must be after start", r.n)
		case r.End.Sub(r.Start) > maxRateSpan:
			return nil, Bad("Rate %d: longer than 31 days", r.n)
		case i > 0 && l[i-1].End.After(r.Start):
			return nil, Bad("Rates %d and %d overlap", l[i-1].n, r.n)
		}
	}
	return l, nil
}

// covered tells whether the stored rates already give exactly this price over the whole span, however they are cut.
func covered(stored []Rate, r Rate) bool {
	at := r.Start
	for _, x := range stored {
		if !x.End.After(at) || !x.Start.Before(r.End) {
			continue
		}
		if x.Start.After(at) || x.E4 != r.E4 {
			return false
		}
		if at = x.End; !at.Before(r.End) {
			return true
		}
	}
	return false
}

// PutTariff stores the rates: they replace what was stored for the same time, whatever sticks out is trimmed, the rest stays.
// A repeat of what is stored changes and records nothing.
func (s *Store) PutTariff(ctx context.Context, in []RateIn) (TariffPut, error) {
	var out TariffPut
	l, err := resolveRates(in)
	if err != nil {
		return out, err
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		stored, err := loadRates(ctx, tx, l[0].Start, l[len(l)-1].End)
		if err != nil {
			return err
		}
		var changed []Rate
		for _, r := range l {
			if !covered(stored, r.Rate) {
				changed = append(changed, r.Rate)
			}
		}
		active := s.activeIn(ctx, tx)
		if len(changed) > 0 || !active {
			for _, r := range changed {
				if err := replaceRate(ctx, tx, r); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES('tariff','1') ON CONFLICT(key) DO UPDATE SET value='1'`); err != nil {
				return err
			}
			lo, hi := l[0].Start, l[len(l)-1].End
			if len(changed) > 0 {
				lo, hi = changed[0].Start, changed[len(changed)-1].End
				if err := s.repriceRange(ctx, tx, lo, hi); err != nil {
					return err
				}
			}
			if err := audit(ctx, tx, s.Now(), "tariff", "", "update", map[string]any{"from": ts(lo), "to": ts(hi), "changed": len(changed), "sent": len(l)}); err != nil {
				return err
			}
		}
		out.Changed = len(changed)
		var last sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT MAX(end_at) FROM tariff`).Scan(&last); err != nil {
			return err
		}
		out.Until = ptp(last)
		return nil
	})
	return out, err
}

func (s *Store) activeIn(ctx context.Context, q dbq) bool {
	var v string
	return q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='tariff'`).Scan(&v) == nil && v == "1"
}

// replaceRate writes r over whatever is stored for its span; the parts of older rates that stick out stay with their price.
func replaceRate(ctx context.Context, tx *sql.Tx, r Rate) error {
	old, err := loadRates(ctx, tx, r.Start, r.End)
	if err != nil {
		return err
	}
	for _, o := range old {
		if !o.Start.Before(r.End) { // loadRates includes a rate that starts exactly at the end
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM tariff WHERE start_at=?`, ts(o.Start)); err != nil {
			return err
		}
		if o.Start.Before(r.Start) {
			if err := putRate(ctx, tx, Rate{o.Start, r.Start, o.E4}); err != nil {
				return err
			}
		}
		if o.End.After(r.End) {
			if err := putRate(ctx, tx, Rate{r.End, o.End, o.E4}); err != nil {
				return err
			}
		}
	}
	return putRate(ctx, tx, r)
}

func putRate(ctx context.Context, tx *sql.Tx, r Rate) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tariff(start_at,end_at,price_e4) VALUES(?,?,?)`, ts(r.Start), ts(r.End), r.E4)
	return err
}

// DeleteTariff stops using the dynamic price: rates from `from` on are removed, the one that spans it is cut. Earlier rates
// stay for the sessions they belong to.
func (s *Store) DeleteTariff(ctx context.Context, from time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var last sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT MAX(end_at) FROM tariff`).Scan(&last); err != nil {
			return err
		}
		active := s.activeIn(ctx, tx)
		r, err := tx.ExecContext(ctx, `DELETE FROM tariff WHERE start_at>=?`, ts(from))
		if err != nil {
			return err
		}
		n, _ := r.RowsAffected()
		r, err = tx.ExecContext(ctx, `UPDATE tariff SET end_at=? WHERE start_at<? AND end_at>?`, ts(from), ts(from), ts(from))
		if err != nil {
			return err
		}
		m, _ := r.RowsAffected()
		if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key='tariff'`); err != nil {
			return err
		}
		if n+m == 0 && !active {
			return nil
		}
		if hi := pt(last.String); last.Valid && hi.After(from) {
			if err := s.repriceRange(ctx, tx, from, hi); err != nil {
				return err
			}
		}
		return audit(ctx, tx, s.Now(), "tariff", "", "delete", map[string]any{"from": ts(from), "removed": n, "cut": m})
	})
}

// repriceRange recomputes the dynamic part of every unbilled session that overlaps the time range.
func (s *Store) repriceRange(ctx context.Context, tx *sql.Tx, lo, hi time.Time) error {
	l, err := ids(ctx, tx, `SELECT id FROM sessions WHERE statement_id IS NULL AND started_at<? AND COALESCE(stopped_at,'9999')>=?`, ts(hi), ts(lo))
	if err != nil {
		return err
	}
	for _, id := range l {
		if err := s.reprice(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// reprice writes the three tariff columns of a session and nothing else: no event, no change of the session.
func (s *Store) reprice(ctx context.Context, tx *sql.Tx, id int64) error {
	f, c, err := s.loadFacts(ctx, tx, id)
	if err != nil || c.stmt.Valid {
		return err
	}
	return s.saveTariff(ctx, tx, id, f, derive(f))
}

func (s *Store) saveTariff(ctx context.Context, tx *sql.Tx, id int64, f Facts, d Derived) error {
	wh, cost, se, err := tariffOf(ctx, tx, f, d)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE sessions SET tariff_wh=?,tariff_cost=?,tariff_start_e4=? WHERE id=?`, wh, cost, se, id)
	return err
}

// tariffOf is what the rates make of a session: energy during known rates, its cost, the rate at the start (nil: none).
func tariffOf(ctx context.Context, q dbq, f Facts, d Derived) (wh, cost int64, start any, err error) {
	end := d.Start
	switch {
	case d.End != nil:
		end = *d.End
	case d.LastAt != nil:
		end = *d.LastAt
	}
	if end.Before(d.Start) {
		end = d.Start
	}
	rates, err := loadRates(ctx, q, d.Start, end)
	if err != nil || len(rates) == 0 {
		return 0, 0, nil, err
	}
	if r := rateAt(rates, d.Start.Unix()); r != nil {
		start = r.E4
	}
	wh, cost = splitTariff(energyCurve(f, d), rates)
	return
}

type cpoint struct{ t, wh int64 } // unix seconds, meter reading

// energyCurve is the energy of a session over time: readings with energy between start and end, clamped so that it begins at
// the meter start and ends at exactly start + energy, whatever corrections, lower stops or the next session did to it.
func energyCurve(f Facts, d Derived) []cpoint {
	if d.MeterStart == nil || d.Energy <= 0 {
		return nil
	}
	lo, hi := *d.MeterStart, *d.MeterStart+d.Energy
	t0 := d.Start.Unix()
	t1 := t0
	switch {
	case d.End != nil:
		t1 = d.End.Unix()
	case d.LastAt != nil:
		t1 = d.LastAt.Unix()
	}
	t1 = max(t1, t0)
	rs := make([]Reading, 0, len(f.Readings))
	for _, r := range f.Readings {
		if r.HasWh {
			rs = append(rs, r)
		}
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].At.Before(rs[j].At) })
	pts := []cpoint{{t0, lo}}
	for _, r := range rs {
		pts = append(pts, cpoint{r.At.Unix(), r.Wh + d.off})
	}
	pts = append(pts, cpoint{t1, hi})
	top := lo
	for i := range pts {
		pts[i].t = min(max(pts[i].t, t0), t1)
		top = max(top, min(max(pts[i].wh, lo), hi))
		pts[i].wh = top
	}
	return pts
}

// splitTariff returns the energy that flowed while a rate was known and what it costs in Wh × price_e4. Between two points
// the energy flows evenly; it is cut at the rate borders with the cumulative values, so rounding loses nothing. A jump at one
// instant costs the rate of that instant. Rates are sorted and do not overlap.
func splitTariff(c []cpoint, rates []Rate) (wh, cost int64) {
	for i := 1; i < len(c); i++ {
		a, b := c[i-1], c[i]
		dw := b.wh - a.wh
		if dw <= 0 {
			continue
		}
		dt := b.t - a.t
		if dt == 0 {
			if r := rateAt(rates, a.t); r != nil {
				wh, cost = wh+dw, cost+dw*r.E4
			}
			continue
		}
		cum := func(t int64) int64 { return dw * (t - a.t) / dt }
		for j := sort.Search(len(rates), func(j int) bool { return rates[j].End.Unix() > a.t }); j < len(rates) && rates[j].Start.Unix() < b.t; j++ {
			lo, hi := max(a.t, rates[j].Start.Unix()), min(b.t, rates[j].End.Unix())
			if hi > lo {
				part := cum(hi) - cum(lo)
				wh, cost = wh+part, cost+part*rates[j].E4
			}
		}
	}
	return
}
