package store

import (
	"context"
	"database/sql"
	"math"
	"sort"
	"time"
)

type Price struct {
	ID        int64      `json:"id"`
	Scope     string     `json:"scope"`
	RefID     int64      `json:"ref_id"`
	PriceE4   *int64     `json:"price_e4"`
	ValidFrom time.Time  `json:"valid_from"`
	ValidTo   *time.Time `json:"valid_to"` // start of the next entry of the same history, nil while current
	Label     string     `json:"label"`
}

// Amount is wh × price_e4 / 100000 in cents, rounded half up.
func Amount(wh, e4 int64) int64 { return cents(wh * e4) }

// cents turns a sum of Wh × price_e4 into cents, rounded half up, also when it is negative.
func cents(total int64) int64 { return floorDiv(total+50000, 100000) }

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// tariffCache is what the rates make of a session (the cache columns tariff_wh, tariff_cost, tariff_start_e4).
type tariffCache struct {
	wh, cost int64
	start    *int64
}

type priced struct {
	e4, cents *int64
	source    string
	total     int64 // Wh × price_e4, unrounded; only meaningful with a price
}

// price is what a session costs: the card's or person's price for all of it; otherwise energy that flowed while a rate was
// known costs that rate and the rest the default price valid at the start. Without a price at all, or without a default
// price for the part outside the rates, there is no price.
func (pb *PriceBook) price(card, person *int64, start time.Time, energy int64, t tariffCache) priced {
	p, src := pb.For(card, person, start)
	if src == "card" || src == "person" || energy == 0 && t.start == nil || energy > 0 && t.wh == 0 {
		if p == nil {
			return priced{}
		}
		total := energy * *p
		c := cents(total)
		return priced{p, &c, src, total}
	}
	if energy == 0 {
		z := int64(0)
		return priced{t.start, &z, "tariff", 0}
	}
	rest := max(0, energy-t.wh)
	total := t.cost
	if rest > 0 {
		if p == nil {
			return priced{}
		}
		total += rest * *p
	}
	c, avg := cents(total), floorDiv(2*total+energy, 2*energy)
	return priced{&avg, &c, "tariff", total}
}

type pkey struct {
	scope string
	ref   int64
}

type PriceBook struct{ m map[pkey][]Price }

func (s *Store) PriceBook(ctx context.Context) (*PriceBook, error) { return loadPrices(ctx, s.r) }

func sortPrices(l []Price) {
	sort.SliceStable(l, func(i, j int) bool {
		if !l[i].ValidFrom.Equal(l[j].ValidFrom) {
			return l[i].ValidFrom.After(l[j].ValidFrom)
		}
		return l[i].ID > l[j].ID
	})
}

func loadPrices(ctx context.Context, q dbq) (*PriceBook, error) {
	all, err := collect(func(r scanner) (p Price, err error) {
		var e sql.NullInt64
		var v string
		err = r.Scan(&p.ID, &p.Scope, &p.RefID, &e, &v, &p.Label)
		p.PriceE4, p.ValidFrom = nullInt(e), pt(v)
		return
	})(q.QueryContext(ctx, `SELECT id,scope,ref_id,price_e4,valid_from,label FROM prices`))
	pb := &PriceBook{m: map[pkey][]Price{}}
	for _, p := range all {
		k := pkey{p.Scope, p.RefID}
		pb.m[k] = append(pb.m[k], p)
	}
	for k := range pb.m {
		sortPrices(pb.m[k])
	}
	return pb, err
}

// with returns a copy of the book including one more entry (dry runs).
func (pb *PriceBook) with(p Price) *PriceBook {
	n := &PriceBook{m: make(map[pkey][]Price, len(pb.m)+1)}
	for k, v := range pb.m {
		n.m[k] = v
	}
	k := pkey{p.Scope, p.RefID}
	n.m[k] = append(append([]Price(nil), pb.m[k]...), p)
	sortPrices(n.m[k])
	return n
}

// lookup returns the latest entry valid at t; found is true even when it ends an override (nil price).
func (pb *PriceBook) lookup(scope string, ref int64, at time.Time) (bool, *int64) {
	for _, p := range pb.m[pkey{scope, ref}] {
		if !p.ValidFrom.After(at) {
			return true, p.PriceE4
		}
	}
	return false, nil
}

// For resolves card, then person, then default price valid at the session start.
func (pb *PriceBook) For(card, person *int64, at time.Time) (*int64, string) {
	if card != nil {
		if f, e := pb.lookup("card", *card, at); f && e != nil {
			return e, "card"
		}
	}
	if person != nil {
		if f, e := pb.lookup("person", *person, at); f && e != nil {
			return e, "person"
		}
	}
	if _, e := pb.lookup("default", 0, at); e != nil {
		return e, "default"
	}
	return nil, ""
}

// ListPrices returns the history of one scope/ref (or everything), newest first, with end dates.
func (s *Store) ListPrices(ctx context.Context, scope string, ref int64) ([]Price, error) {
	pb, err := s.PriceBook(ctx)
	if err != nil {
		return nil, err
	}
	out := []Price{}
	keys := []pkey{{scope, ref}}
	if scope == "" {
		keys = keys[:0]
		for k := range pb.m {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].scope != keys[j].scope {
				return keys[i].scope < keys[j].scope
			}
			return keys[i].ref < keys[j].ref
		})
	}
	for _, k := range keys {
		l := append([]Price(nil), pb.m[k]...)
		for i := 1; i < len(l); i++ {
			t := l[i-1].ValidFrom
			l[i].ValidTo = &t
		}
		out = append(out, l...)
	}
	return out, nil
}

func (s *Store) checkPrice(ctx context.Context, q dbq, scope string, ref int64, e4 *int64) (int64, error) {
	if scope != "default" && scope != "person" && scope != "card" {
		return 0, Bad("Invalid scope")
	}
	if scope == "default" {
		ref = 0
		if e4 == nil {
			return 0, Bad("The default price needs a value")
		}
	}
	if e4 != nil && (*e4 < 0 || *e4 > 10_000_000) {
		return 0, Bad("Price out of range")
	}
	if scope != "default" {
		tbl := map[string]string{"person": "people", "card": "cards"}[scope]
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM `+tbl+` WHERE id=?`, ref).Scan(&n); err != nil || n == 0 {
			return 0, Bad("Unknown reference")
		}
	}
	return ref, nil
}

// AddPrice appends to the price history; a nil price ends an override. Billed sessions are never touched.
func (s *Store) AddPrice(ctx context.Context, scope string, ref int64, e4 *int64, from time.Time, label string) (int64, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if ref, err = s.checkPrice(ctx, tx, scope, ref, e4); err != nil {
			return err
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO prices(scope,ref_id,price_e4,valid_from,label,created_at) VALUES(?,?,?,?,?,?)`, scope, ref, e4, ts(from), label, ts(s.Now()))
		if err != nil {
			return err
		}
		id, _ = r.LastInsertId()
		return audit(ctx, tx, s.Now(), "price", id, "create", map[string]any{"scope": scope, "ref_id": ref, "price_e4": e4, "valid_from": ts(from), "label": label})
	})
	return id, err
}

type PricePatch struct {
	PriceE4   Opt[int64] `json:"price_e4"`
	ValidFrom *string    `json:"valid_from"`
	Label     *string    `json:"label"`
}

func (s *Store) UpdatePrice(ctx context.Context, id int64, p PricePatch) error {
	var from any
	if p.ValidFrom != nil {
		t, err := ParseWhen(*p.ValidFrom, s.Loc, false)
		if err != nil {
			return err
		}
		from = ts(t)
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var scope, vf, label string
		var ref int64
		var e4 sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT scope,ref_id,price_e4,valid_from,label FROM prices WHERE id=?`, id).Scan(&scope, &ref, &e4, &vf, &label); err != nil {
			return notFound(err)
		}
		r := &run{ctx: ctx, tx: tx}
		if p.PriceE4.Set {
			if _, err := s.checkPrice(ctx, tx, scope, ref, p.PriceE4.V); err != nil {
				return err
			}
			r.x(`UPDATE prices SET price_e4=? WHERE id=?`, p.PriceE4.arg(), id)
		}
		if from != nil {
			r.x(`UPDATE prices SET valid_from=? WHERE id=?`, from, id)
		}
		if p.Label != nil {
			r.x(`UPDATE prices SET label=? WHERE id=?`, *p.Label, id)
		}
		if r.err != nil {
			return r.err
		}
		return audit(ctx, tx, s.Now(), "price", id, "update", map[string]any{"before": map[string]any{"price_e4": nullInt(e4), "valid_from": vf, "label": label}, "patch": p})
	})
}

func (s *Store) DeletePrice(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var scope, vf, label string
		var ref int64
		var e4 sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT scope,ref_id,price_e4,valid_from,label FROM prices WHERE id=?`, id).Scan(&scope, &ref, &e4, &vf, &label); err != nil {
			return notFound(err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM prices WHERE id=?`, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "price", id, "delete", map[string]any{"scope": scope, "ref_id": ref, "price_e4": nullInt(e4), "valid_from": vf, "label": label})
	})
}

type PricePreview struct {
	Changed        int   `json:"changed"`
	OldCents       int64 `json:"old_cents"`
	NewCents       int64 `json:"new_cents"`
	BilledUnchange int   `json:"billed_unchanged"`
}

// PreviewPrice reports which unbilled sessions a new entry would re-price.
func (s *Store) PreviewPrice(ctx context.Context, scope string, ref int64, e4 *int64, from time.Time) (PricePreview, error) {
	var out PricePreview
	ref, err := s.checkPrice(ctx, s.r, scope, ref, e4)
	if err != nil {
		return out, err
	}
	pb, err := s.PriceBook(ctx)
	if err != nil {
		return out, err
	}
	nb := pb.with(Price{ID: math.MaxInt64, Scope: scope, RefID: ref, PriceE4: e4, ValidFrom: from})
	no, yes := false, true
	list, err := s.All(ctx, SessionFilter{From: &from, Billed: &no})
	if err != nil {
		return out, err
	}
	for _, x := range list {
		if x.Ignored {
			continue
		}
		np := nb.price(x.CardID, x.PersonID, x.StartedAt, x.EnergyWh, x.tar)
		if sameE4(x.PriceE4, np.e4) && sameE4(x.AmountCents, np.cents) {
			continue
		}
		out.Changed++
		if x.AmountCents != nil {
			out.OldCents += *x.AmountCents
		}
		if np.cents != nil {
			out.NewCents += *np.cents
		}
	}
	billed, err := s.All(ctx, SessionFilter{From: &from, Billed: &yes})
	out.BilledUnchange = len(billed)
	return out, err
}

func sameE4(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// ResolveCard finds a card by UID or id; an all-digit value is a UID if such a card exists, else an id.
func (s *Store) ResolveCard(ctx context.Context, v string) (Card, error) {
	v = NormUID(v)
	byUID := func() (Card, error) {
		return scanCard(s.r.QueryRowContext(ctx, `SELECT `+cardCols+cardFrom+` WHERE c.uid=?`, v))
	}
	digits := v != ""
	for _, r := range v {
		digits = digits && r >= '0' && r <= '9'
	}
	c, err := byUID()
	if err == nil {
		return c, nil
	}
	if err != sql.ErrNoRows {
		return c, err
	}
	if digits {
		var id int64
		for _, r := range v {
			id = id*10 + int64(r-'0')
			if id > 1<<50 {
				break
			}
		}
		return s.GetCard(ctx, id)
	}
	return Card{}, &Err{404, "Unknown card"}
}
