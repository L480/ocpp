package store

import (
	"context"
	"slices"
	"time"
)

// CostItem is what the whole session costs if it stops at EnergyWh.
type CostItem struct {
	EnergyWh    int64 `json:"energy_wh"`
	AmountCents int64 `json:"amount_cents"`
}

// StopCosts is the price shown next to the "stop after" amounts. Approx: the part still to come is a forecast from rates.
type StopCosts struct {
	Approx bool       `json:"approx"`
	Items  []CostItem `json:"items"`
}

const (
	defaultPowerW = 11040
	wattsPerAmp   = 690 // three phases at 230 V
	usualMinW     = 500
	forecastDays  = 14
	costStep      = 300 // seconds: 15 minute and hourly borders fall on it
	wsCents       = 3600 * 100000
)

// RunningCosts is the price list for the running session x (as RunningSession returns it); nil when no price is known.
func (s *Store) RunningCosts(ctx context.Context, x Session, rule Rule) (*StopCosts, error) {
	if x.AmountCents == nil && x.EnergyWh > 0 {
		return nil, nil
	}
	in := costIn{card: x.CardID, person: x.PersonID, start: x.StartedAt, charged: x.EnergyWh, baseWh: x.costWh, baseTotal: x.costTotal,
		tariffSoFar: x.tar.wh > 0, rule: rule, uid: x.UID, stopAfter: x.StopAfterWh}
	if x.PowerW != nil && *x.PowerW > usualMinW {
		in.power = *x.PowerW
	}
	c, err := s.costs(ctx, in)
	if err != nil || len(c.Items) == 0 {
		return nil, err
	}
	return &c, nil
}

// StartCosts is the price list for a start now with the card; without a known price the list is empty.
func (s *Store) StartCosts(ctx context.Context, card Card, rule Rule) (StopCosts, error) {
	return s.costs(ctx, costIn{card: &card.ID, person: &card.PersonID, start: s.Now(), rule: rule, uid: card.UID})
}

// PriceNow is what a kWh costs right now with the card, nil without a price. dynamic: it is the current rate, which can change.
func (s *Store) PriceNow(ctx context.Context, card Card) (e4 *int64, dynamic bool, err error) {
	pb, err := s.PriceBook(ctx)
	if err != nil {
		return nil, false, err
	}
	now := s.Now()
	p, src := pb.For(&card.ID, &card.PersonID, now)
	if src == "card" || src == "person" {
		return p, false, nil
	}
	r, err := s.RateAt(ctx, now)
	if err != nil || r == nil {
		return p, false, err
	}
	return &r.E4, true, nil
}

type costIn struct {
	card, person *int64
	start        time.Time
	charged      int64 // Wh
	baseWh       int64 // the energy that baseTotal (Wh × price_e4, unrounded) covers
	baseTotal    int64
	tariffSoFar  bool
	rule         Rule
	uid          string
	power        int64 // W now, 0 = unknown
	stopAfter    *int64
}

func (s *Store) costs(ctx context.Context, in costIn) (StopCosts, error) {
	out := StopCosts{Items: []CostItem{}}
	var targets []int64
	for k := int64(5000); k <= 100000; k += 5000 {
		if k > in.charged {
			targets = append(targets, k)
		}
	}
	if sa := in.stopAfter; sa != nil && *sa > in.charged && !slices.Contains(targets, *sa) {
		targets = append(targets, *sa)
		slices.Sort(targets)
	}
	now := s.Now()
	pb, err := s.PriceBook(ctx)
	if err != nil {
		return out, err
	}
	p, src := pb.For(in.card, in.person, in.start)
	rates, err := loadRates(ctx, s.r, now.Add(-24*time.Hour), now.Add(forecastDays*24*time.Hour))
	if err != nil {
		return out, err
	}
	ahead := false
	for _, r := range rates {
		ahead = ahead || r.End.After(now)
	}
	if src == "card" || src == "person" || src == "default" && !ahead && !in.tariffSoFar {
		for _, wh := range targets {
			out.Items = append(out.Items, CostItem{wh, Amount(wh, *p)})
		}
		return out, nil
	}
	if !ahead && p == nil {
		return out, nil
	}
	power := in.power
	if power == 0 {
		if power = s.usualPower(ctx, in.uid); power == 0 {
			power = defaultPowerW
		}
	}
	rule := in.rule
	if rule.Chosen != nil && *rule.Chosen == 0 { // a pause chosen by hand has no end: forecast as if it went on now
		rule.Chosen = nil
	}
	priceAt := func(t int64) (e4 int64, used, ok bool) {
		if r := rateAt(rates, t); r != nil {
			return r.E4, true, true
		}
		for c := t - 86400; ahead && c >= now.Unix()-86400; c -= 86400 { // rates that ended are no forecast
			if r := rateAt(rates, c); r != nil {
				return r.E4, true, true
			}
		}
		if src == "default" {
			return *p, false, true
		}
		return 0, false, false
	}
	t, horizon := now.Unix(), now.Unix()+forecastDays*86400
	segEnd := t
	var amps *int64
	acc, cum := in.baseTotal*3600, in.baseWh*3600
	var usedRate bool
	for i := 0; t < horizon && len(out.Items) < len(targets); {
		if t >= segEnd {
			segs := rule.Segments(time.Unix(t, 0), s.Loc, 2)
			amps, segEnd = nil, horizon
			if len(segs) > 0 {
				amps = &segs[0].Amps
				if len(segs) > 1 {
					segEnd = min(segs[1].From.Unix(), horizon)
				}
			}
		}
		if amps != nil && *amps == 0 {
			t = segEnd
			continue
		}
		end := min((t/costStep+1)*costStep, segEnd)
		w := power
		if amps != nil {
			w = min(w, *amps*wattsPerAmp)
		}
		e4, used, ok := priceAt(t)
		if !ok {
			break
		}
		usedRate = usedRate || used
		ws := w * (end - t)
		for ; i < len(targets) && cum+ws >= targets[i]*3600; i++ {
			total := acc + (targets[i]*3600-cum)*e4
			out.Items = append(out.Items, CostItem{targets[i], floorDiv(2*total+wsCents, 2*wsCents)})
			out.Approx = out.Approx || usedRate
		}
		cum, acc, t = cum+ws, acc+ws*e4, end
	}
	return out, nil
}

// usualPower is the average power above 500 W of the card's last finished session with at least 1 kWh, 0 if there is none.
func (s *Store) usualPower(ctx context.Context, uid string) int64 {
	var w *int64
	_ = s.r.QueryRowContext(ctx, `SELECT SUM(power_w)/COUNT(*) FROM meter_values WHERE power_w>? AND session_id=(
		SELECT id FROM sessions WHERE uid=? AND state IN ('completed','estimated') AND ignored=0 AND energy_wh>=1000 ORDER BY started_at DESC,id DESC LIMIT 1)`, usualMinW, NormUID(uid)).Scan(&w)
	if w == nil {
		return 0
	}
	return *w
}
