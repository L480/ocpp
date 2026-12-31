package ocpp

import (
	"context"
	"errors"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

var errNoReport = store.Conflict("The charger can't report its current limit")

// checkDelay is how long a charger gets to apply a profile before it is asked what it applies.
const checkDelay = 5 * time.Second

type compositeResp struct {
	Status        fstr  `json:"status"`
	ScheduleStart ftime `json:"scheduleStart"`
	Schedule      *struct {
		Unit    fstr `json:"chargingRateUnit"`
		Periods []struct {
			Start fnum `json:"startPeriod"`
			Limit fstr `json:"limit"`
		} `json:"chargingSchedulePeriod"`
	} `json:"chargingSchedule"`
}

// limitNow is the limit that applies at now: the last period that has started, the first one without a usable start. Unknown is nil.
func (r compositeResp) limitNow(now time.Time) *float64 {
	if !eq(string(r.Status), "Accepted") || r.Schedule == nil || len(r.Schedule.Periods) == 0 || r.Schedule.Unit != "" && !eq(string(r.Schedule.Unit), "A") {
		return nil
	}
	vals := make([]float64, len(r.Schedule.Periods))
	for i, p := range r.Schedule.Periods {
		v, err := strconv.ParseFloat(strings.TrimSpace(string(p.Limit)), 64)
		if err != nil || math.IsNaN(v) || v < 0 || v > 1000 || !p.Start.OK {
			return nil
		}
		vals[i] = v
	}
	pick := 0
	if r.ScheduleStart.OK {
		el := now.Sub(r.ScheduleStart.T) / time.Second
		best := int64(-1)
		for i, p := range r.Schedule.Periods {
			if p.Start.V <= int64(el) && p.Start.V > best {
				pick, best = i, p.Start.V
			}
		}
	}
	return &vals[pick]
}

// composite asks which limit applies on a connector now. An unknown answer is nil; a charger that does not know the command or does not answer it is not asked again until it reconnects.
func (c *conn) composite(ctx context.Context, connector int) (*float64, error) {
	if c.cs.noComposite.Load() {
		return nil, nil
	}
	var r compositeResp
	err := c.Call(ctx, "GetCompositeSchedule", map[string]any{"connectorId": connector, "duration": 60, "chargingRateUnit": "A"}, &r)
	var ce *CallError
	switch {
	case errors.As(err, &ce) && (ce.Code == "NotImplemented" || ce.Code == "NotSupported"):
		c.cs.noComposite.Store(true)
		return nil, nil
	case errors.As(err, &ce):
		return nil, nil
	case err == ErrOffline || ctx.Err() != nil:
		return nil, err
	case err != nil: // silent or unreadable: asking again would hold up every change of the current
		c.cs.noComposite.Store(true)
		return nil, err
	case eq(string(r.Status), "NotSupported"):
		c.cs.noComposite.Store(true)
	}
	return r.limitNow(c.srv.St.Now()), nil
}

// CheckLimit asks the charger which current limit it applies on a connector now; nil means it reports none.
func (s *Server) CheckLimit(ctx context.Context, cp string, connector int) (*int64, error) {
	c := s.conn(cp)
	if c == nil {
		return nil, ErrOffline
	}
	if c.cs.noComposite.Load() {
		return nil, errNoReport
	}
	lim, err := c.composite(ctx, max(connector, 1))
	if err != nil {
		return nil, err
	}
	if lim == nil {
		if c.cs.noComposite.Load() {
			return nil, errNoReport
		}
		return nil, nil
	}
	v := int64(math.Round(*lim))
	return &v, nil
}

// verifyLimit checks what the charger applies once it had checkDelay for an accepted profile. A higher answer is asked
// again in the next sweep and a second one is a mismatch; a lower limit is the charger's own and fine. Nothing is sent again.
func (c *conn) verifyLimit(ctx context.Context, j store.CurrentJob, want int64) {
	e := c.cs.get(j.SessionID)
	if e.done || e.state == "mismatch" || c.cs.noComposite.Load() || c.srv.St.Now().Sub(e.at) < checkDelay {
		return
	}
	lim, err := c.composite(ctx, j.Connector)
	if err != nil {
		log.Printf("ocpp: %s check of the limit of session %d: %v", c.id, j.SessionID, err)
		return
	}
	c.cs.set(j.SessionID, func(e *curEntry) {
		e.reported = lim
		switch {
		case lim == nil || *lim <= float64(want)+0.5:
			e.done = true
		case e.checks > 0:
			e.state = "mismatch"
		default:
			e.checks++
		}
	})
}
