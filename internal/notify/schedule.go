// Package notify owns everything that leaves the process on its own: scheduled statement emails,
// event notifications and webhooks, all on one delivery queue.
package notify

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is the monthly statement email: day 1-28 at HH:MM local time.
type Schedule struct {
	Enabled bool   `json:"enabled"`
	Day     int    `json:"day"`
	Time    string `json:"time"`
}

var DefaultSchedule = Schedule{Day: 1, Time: "08:00"}

func (s Schedule) clock() (int, int, error) {
	p := strings.Split(s.Time, ":")
	if len(p) != 2 {
		return 0, 0, fmt.Errorf("time must be HH:MM")
	}
	h, e1 := strconv.Atoi(p[0])
	m, e2 := strconv.Atoi(p[1])
	if e1 != nil || e2 != nil || len(p[0]) != 2 || len(p[1]) != 2 || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("time must be HH:MM")
	}
	return h, m, nil
}

func (s Schedule) Validate() error {
	if s.Day < 1 || s.Day > 28 {
		return fmt.Errorf("day must be between 1 and 28")
	}
	_, _, err := s.clock()
	return err
}

// At is the run time in a month. A local time that does not exist (spring forward) runs at the first
// minute after the gap; a time that happens twice (fall back) uses the first occurrence.
func (s Schedule) At(year int, month time.Month, loc *time.Location) time.Time {
	h, m, _ := s.clock()
	naive := time.Date(year, month, s.Day, h, m, 0, 0, time.UTC)
	off := func(t time.Time) int { _, o := t.In(loc).Zone(); return o }
	before, after := off(naive.Add(-36*time.Hour)), off(naive.Add(36*time.Hour))
	var cands []time.Time
	for _, o := range []int{before, after} {
		c := naive.Add(-time.Duration(o) * time.Second)
		l := c.In(loc)
		if l.Hour() == h && l.Minute() == m && l.Day() == s.Day {
			cands = append(cands, c)
		}
	}
	switch len(cands) {
	case 0: // inside a gap
		t := naive.Add(-time.Duration(after) * time.Second)
		for ; off(t) == before; t = t.Add(time.Minute) {
		}
		return t
	case 2:
		if cands[1].Before(cands[0]) {
			return cands[1]
		}
	}
	return cands[0]
}

// Latest is the most recent run time that is not after now.
func (s Schedule) Latest(now time.Time, loc *time.Location) time.Time {
	l := now.In(loc)
	t := s.At(l.Year(), l.Month(), loc)
	if t.After(now) {
		p := time.Date(l.Year(), l.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, -1, 0)
		t = s.At(p.Year(), p.Month(), loc)
	}
	return t
}

// Next is the first run time after now.
func (s Schedule) Next(now time.Time, loc *time.Location) time.Time {
	l := now.In(loc)
	t := s.At(l.Year(), l.Month(), loc)
	if !t.After(now) {
		n := time.Date(l.Year(), l.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, 1, 0)
		t = s.At(n.Year(), n.Month(), loc)
	}
	return t
}

// RunKey identifies a run by the local month it happens in.
func RunKey(t time.Time, loc *time.Location) string { return t.In(loc).Format("2006-01") }

// BilledMonth is the month a run bills: the previous one, as "YYYY-MM" and its last day.
func BilledMonth(run time.Time, loc *time.Location) (period, end string) {
	l := run.In(loc)
	last := time.Date(l.Year(), l.Month(), 0, 12, 0, 0, 0, loc)
	return last.Format("2006-01"), last.Format("2006-01-02")
}
