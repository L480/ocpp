package api

import (
	"context"
	"net/http"
	"sort"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

type personMonth struct {
	PersonID    int64  `json:"person_id"`
	Name        string `json:"name"`
	EnergyWh    int64  `json:"energy_wh"`
	PricedWh    int64  `json:"priced_wh"` // the part of energy_wh that has a price, for the average
	AmountCents int64  `json:"amount_cents"`
	Count       int    `json:"count"`
	LimitWh     *int64 `json:"limit_wh"`
}

type unbilled struct {
	PersonID    int64  `json:"person_id"`
	Name        string `json:"name"`
	EnergyWh    int64  `json:"energy_wh"`
	AmountCents int64  `json:"amount_cents"`
	Count       int    `json:"count"`
	NoPrice     int    `json:"no_price"`
}

type monthSeries struct {
	PersonID int64   `json:"person_id"`
	Name     string  `json:"name"`
	EnergyWh []int64 `json:"energy_wh"`
}

func monthKey(t time.Time, loc *time.Location) string { return t.In(loc).Format("2006-01") }

// overview: everything the start page needs in one request.
func (s *Server) overview(r *http.Request) (any, error) {
	ctx, loc := r.Context(), s.St.Loc
	now := s.St.Now()
	cps, err := s.St.ListCPs(ctx)
	if err != nil {
		return nil, err
	}
	live := make([]cpView, len(cps))
	for i, c := range cps {
		live[i] = s.cpView(ctx, c)
		live[i].Config = nil
	}
	people, err := s.St.ListPeople(ctx, true)
	if err != nil {
		return nil, err
	}
	all, err := s.St.All(ctx, store.SessionFilter{})
	if err != nil {
		return nil, err
	}
	names := map[int64]string{0: "Unassigned"}
	limits := map[int64]*int64{}
	for _, p := range people {
		names[p.ID], limits[p.ID] = p.Name, p.MonthlyLimitWh
	}
	cur := monthKey(now, loc)
	months := make([]string, 12)
	idx := map[string]int{}
	first := time.Date(now.In(loc).Year(), now.In(loc).Month(), 1, 0, 0, 0, 0, loc).AddDate(0, -11, 0)
	for i := range months {
		months[i] = first.AddDate(0, i, 0).Format("2006-01")
		idx[months[i]] = i
	}
	month := map[int64]*personMonth{}
	ub := map[int64]*unbilled{}
	series := map[int64]*monthSeries{}
	var review, gaps, unassigned int
	var gapWh int64
	for _, x := range all {
		if x.Ignored { // not ours: no energy, no count, no review
			continue
		}
		var p int64
		if x.PersonID != nil {
			p = *x.PersonID
		}
		mk := monthKey(x.StartedAt, loc)
		if mk == cur {
			m := month[p]
			if m == nil {
				m = &personMonth{PersonID: p, Name: names[p], LimitWh: limits[p]}
				month[p] = m
			}
			m.EnergyWh += x.EnergyWh
			m.Count++
			if x.AmountCents != nil {
				m.AmountCents += *x.AmountCents
				m.PricedWh += x.EnergyWh
			}
		}
		if i, ok := idx[mk]; ok {
			ms := series[p]
			if ms == nil {
				ms = &monthSeries{PersonID: p, Name: names[p], EnergyWh: make([]int64, 12)}
				series[p] = ms
			}
			ms.EnergyWh[i] += x.EnergyWh
		}
		if x.Billed {
			continue
		}
		rv, un, gap := x.Attention()
		if rv {
			review++
		}
		if gap {
			gaps++
			gapWh += *x.GapBeforeWh
		}
		if un {
			unassigned++
		}
		if x.BillableIgnoringPrice() {
			u := ub[p]
			if u == nil {
				u = &unbilled{PersonID: p, Name: names[p]}
				ub[p] = u
			}
			u.EnergyWh += x.EnergyWh
			u.Count++
			if x.AmountCents != nil {
				u.AmountCents += *x.AmountCents
			} else {
				u.NoPrice++
			}
		}
	}
	monthList, unbilledList, seriesList := []personMonth{}, []unbilled{}, []monthSeries{}
	for _, v := range month {
		monthList = append(monthList, *v)
	}
	for _, v := range ub {
		unbilledList = append(unbilledList, *v)
	}
	for _, v := range series {
		seriesList = append(seriesList, *v)
	}
	sort.Slice(monthList, func(i, j int) bool { return monthList[i].Name < monthList[j].Name })
	sort.Slice(unbilledList, func(i, j int) bool { return unbilledList[i].Name < unbilledList[j].Name })
	sort.Slice(seriesList, func(i, j int) bool { return seriesList[i].Name < seriesList[j].Name })
	unknown, err := s.St.UnknownCPs(ctx)
	if err != nil {
		return nil, err
	}
	rej, err := s.St.RejectedTags(ctx)
	if err != nil {
		return nil, err
	}
	prices, err := s.St.PriceBook(ctx)
	if err != nil {
		return nil, err
	}
	dp, _ := prices.For(nil, nil, now)
	rate, err := s.St.RateAt(ctx, now)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"charge_points": live,
		"month":         map[string]any{"key": cur, "people": monthList},
		"unbilled":      unbilledList,
		"months":        map[string]any{"keys": months, "people": seriesList},
		"warnings": map[string]any{
			"needs_review": review, "gaps": gaps, "gap_wh": gapWh, "unassigned": unassigned,
			"unknown_charge_points": len(unknown), "rejected_cards": len(rej), "default_price_missing": dp == nil && rate == nil, "tariff_missing": rate == nil && s.St.TariffActive(ctx), "email_unresolved": s.emailUnresolved(ctx),
		},
	}, nil
}

// emailUnresolved counts statement emails that failed or are in an unknown state.
func (s *Server) emailUnresolved(ctx context.Context) int64 {
	st, err := s.St.Stats(ctx)
	if err != nil {
		return 0
	}
	return st.EmailUnresolved["failed"] + st.EmailUnresolved["unknown"]
}
