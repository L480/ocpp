package store

import (
	"context"
	"database/sql"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// TopCurrent is the highest current that can be chosen while the charger has no maximum of its own.
const TopCurrent = 32

const (
	minAmps = 6
	maxAmps = 80
)

// Schedule is the daily charging schedule of a card in the local time of the server zone; it may cross midnight.
type Schedule struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Enforced bool     `json:"enforced"`       // no session can skip it
	Days     []string `json:"days,omitempty"` // the days a window starts on; empty = every day
}

// DayNames are the weekdays of Schedule.Days in the order of time.Weekday from Monday on.
var DayNames = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// dayIndex is Monday = 0.
func dayIndex(w time.Weekday) int { return (int(w) + 6) % 7 }

// mask has bit i set for the day DayNames[i]; Days was checked, nil means every day.
func (h Schedule) mask() uint8 {
	if len(h.Days) == 0 {
		return 127
	}
	var m uint8
	for _, d := range h.Days {
		for i, n := range DayNames {
			if d == n {
				m |= 1 << i
			}
		}
	}
	return m
}

// normalize puts the days in weekday order and drops the list when it has all seven.
func (h *Schedule) normalize() {
	if m := h.mask(); m == 127 {
		h.Days = nil
	} else {
		h.Days = h.Days[:0:0]
		for i, n := range DayNames {
			if m&(1<<i) != 0 {
				h.Days = append(h.Days, n)
			}
		}
	}
}

func (h Schedule) checkDays() error {
	if h.Days == nil {
		return nil
	}
	if len(h.Days) == 0 {
		return Bad("Choose at least one day for the charging schedule")
	}
	seen := map[string]bool{}
	for _, d := range h.Days {
		if !slices.Contains(DayNames, d) {
			return Bad("Unknown day %q, use mon, tue, wed, thu, fri, sat or sun", d)
		}
		if seen[d] {
			return Bad("The day %s is listed twice", d)
		}
		seen[d] = true
	}
	return nil
}

func daysText(days []string) string {
	if len(days) == 0 {
		return ""
	}
	return strings.Join(days, ",")
}

var hmRe = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)

func hm(s string) (int, bool) {
	m := hmRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	return int(m[1][0]-'0')*600 + int(m[1][1]-'0')*60 + int(m[2][0]-'0')*10 + int(m[2][1]-'0'), true
}

func (h Schedule) Check() error {
	f, ok1 := hm(h.From)
	t, ok2 := hm(h.To)
	switch {
	case !ok1 || !ok2:
		return Bad("The charging schedule needs a start and an end as HH:MM")
	case f == t:
		return Bad("The charging schedule must not start and end at the same time")
	}
	return h.checkDays()
}

// Current is what the rule gives a session now; State is added by the OCPP server, which knows what the charger has.
type Current struct {
	Limit          *int64     `json:"limit"` // what the car may draw now: nil = no limit, 0 = paused
	Chosen         *int64     `json:"chosen"`
	Default        *int64     `json:"default"`
	Highest        int64      `json:"highest"`
	Schedule       *Schedule  `json:"schedule"`
	IgnoreSchedule bool       `json:"ignore_schedule"`
	ChangesAt      *time.Time `json:"changes_at"`
	State          string     `json:"state"`    // "", pending, applied, rejected, not_supported, mismatch
	Reported       *int64     `json:"reported"` // what the charger says it applies, null = unknown
}

// Rule holds everything that decides the current of a session.
type Rule struct {
	ChargerMax     *int64
	CardMax        *int64
	CardDefault    *int64
	Schedule       *Schedule
	Chosen         *int64
	IgnoreSchedule bool
}

// Highest is the most the card may draw on this charger.
func (r Rule) Highest() int64 {
	h := int64(TopCurrent)
	if r.ChargerMax != nil {
		h = *r.ChargerMax
	}
	if r.CardMax != nil {
		h = min(h, *r.CardMax)
	}
	return h
}

// Default applies without a choice: the lowest of the card's default and both maxima that are set, never above the highest.
func (r Rule) Default() *int64 {
	var d *int64
	for _, v := range []*int64{r.CardDefault, r.CardMax, r.ChargerMax} {
		if v != nil && (d == nil || *v < *d) {
			x := min(*v, r.Highest())
			d = &x
		}
	}
	return d
}

// Wanted is the chosen current or the default, capped by a maximum that was lowered later; nil = no limit.
func (r Rule) Wanted() *int64 {
	v := r.Chosen
	if v == nil {
		v = r.Default()
	}
	if v == nil {
		return nil
	}
	x := min(*v, r.Highest())
	return &x
}

// Limited tells whether the rule ever limits anything.
func (r Rule) Limited() bool { return r.Wanted() != nil || r.scheduleActive() }

func (r Rule) scheduleActive() bool { return r.Schedule != nil && !r.skips() }

// skips: an enforced schedule also holds for a session that skipped it before.
func (r Rule) skips() bool { return r.IgnoreSchedule && (r.Schedule == nil || !r.Schedule.Enforced) }

// CheckChosen validates a chosen current: 0 (pause) or 6 up to the highest.
func (r Rule) CheckChosen(v int64) error {
	h := r.Highest()
	switch {
	case v == 0:
		return nil
	case v < minAmps || v > maxAmps:
		return Bad("The current must be 0 (pause) or between 6 and %d A", h)
	case v > h && r.CardMax != nil && *r.CardMax == h:
		return Bad("At most %d A with this card", h)
	case v > h && r.ChargerMax != nil && *r.ChargerMax == h:
		return Bad("At most %d A on this charger", h)
	case v > h:
		return Bad("At most %d A", h)
	}
	return nil
}

// CurrentChange is a change of a session's choice: absent = unchanged, a chosen null = back to the default.
type CurrentChange struct {
	Chosen         Opt[int64]
	IgnoreSchedule *bool
	StopAfter      Opt[int64] // Wh, null = none
}

func (c CurrentChange) Empty() bool {
	return !c.Chosen.Set && c.IgnoreSchedule == nil && !c.StopAfter.Set
}

// CheckStopAfter validates a "stop after" energy in Wh.
func CheckStopAfter(v int64) error {
	if v < 100 || v > 200000 {
		return Bad("Stop after must be between 0.1 and 200 kWh")
	}
	return nil
}

// Apply validates a change and returns the rule with it.
func (r Rule) Apply(c CurrentChange) (Rule, error) {
	if c.Chosen.Set {
		if c.Chosen.V == nil {
			r.Chosen = nil
		} else {
			if err := r.CheckChosen(*c.Chosen.V); err != nil {
				return r, err
			}
			v := *c.Chosen.V
			r.Chosen = &v
		}
	}
	if c.IgnoreSchedule != nil {
		if *c.IgnoreSchedule && r.Schedule != nil && r.Schedule.Enforced {
			return r, Bad("The schedule of this card can't be skipped")
		}
		r.IgnoreSchedule = *c.IgnoreSchedule
	}
	return r, nil
}

// Segment is a current that applies from a time on.
type Segment struct {
	From time.Time
	Amps int64
}

type boundary struct {
	at time.Time
	in bool // the schedule starts
}

// boundaries lists the next times a window of the schedule begins or ends, in the local wall clock; time.Date keeps them right
// across a DST change. A window belongs to the day it starts on, and a single day a week needs a look 8 days ahead.
func (r Rule) boundaries(now time.Time, loc *time.Location) []boundary {
	f, _ := hm(r.Schedule.From)
	t, _ := hm(r.Schedule.To)
	m := r.Schedule.mask()
	l := now.In(loc)
	over := 0
	if f > t {
		over = 1
	}
	var out []boundary
	for d := -1; d <= 8; d++ {
		start := time.Date(l.Year(), l.Month(), l.Day()+d, f/60, f%60, 0, 0, loc)
		if m&(1<<dayIndex(start.Weekday())) == 0 {
			continue
		}
		end := time.Date(l.Year(), l.Month(), l.Day()+d+over, t/60, t%60, 0, 0, loc)
		for _, b := range []boundary{{start, true}, {end, false}} {
			if b.at.After(now) {
				out = append(out, b)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

func (r Rule) insideSchedule(now time.Time, loc *time.Location) bool {
	f, _ := hm(r.Schedule.From)
	t, _ := hm(r.Schedule.To)
	m := r.Schedule.mask()
	l := now.In(loc)
	min := l.Hour()*60 + l.Minute()
	today := m&(1<<dayIndex(l.Weekday())) != 0
	if f < t {
		return today && min >= f && min < t
	}
	yesterday := m&(1<<dayIndex((l.Weekday()+6)%7)) != 0
	return today && min >= f || yesterday && min < t
}

// pausedAt: the rule asks for 0 A at that time, so a car that stands still is not done but waiting.
func (r Rule) pausedAt(t time.Time, loc *time.Location) bool {
	seg := r.Segments(t, loc, 1)
	return len(seg) > 0 && seg[0].Amps == 0
}

// Segments lists what applies from now on: the first is valid now, the next ones start where the schedule begins or ends, at most n.
// Nothing (nil) means no limit at all.
func (r Rule) Segments(now time.Time, loc *time.Location, n int) []Segment {
	w := r.Wanted()
	if !r.scheduleActive() {
		if w == nil {
			return nil
		}
		return []Segment{{now, *w}}
	}
	amps := func(in bool) int64 {
		switch {
		case !in:
			return 0
		case w != nil:
			return *w
		}
		return r.Highest()
	}
	out := []Segment{{now, amps(r.insideSchedule(now, loc))}}
	for _, b := range r.boundaries(now, loc) {
		if len(out) >= max(n, 1) {
			break
		}
		if a := amps(b.in); a != out[len(out)-1].Amps {
			out = append(out, Segment{b.at, a})
		}
	}
	return out
}

// View is the rule as shown to the API.
func (r Rule) View(now time.Time, loc *time.Location) Current {
	c := Current{Chosen: r.Chosen, Default: r.Default(), Highest: r.Highest(), IgnoreSchedule: r.skips()}
	if r.Schedule != nil {
		h := *r.Schedule
		c.Schedule = &h
	}
	if s := r.Segments(now, loc, 1); len(s) > 0 {
		c.Limit = &s[0].Amps
	}
	if r.scheduleActive() {
		if b := r.boundaries(now, loc); len(b) > 0 {
			t := b[0].at.UTC()
			c.ChangesAt = &t
		}
	}
	return c
}

// CurrentJob is a running session with what decides its current.
type CurrentJob struct {
	SessionID int64
	Connector int
	Rule      Rule
	Sent      bool // the charger may hold a profile of this session
}

const jobSQL = `SELECT s.id,s.connector_id,cp.max_a,c.max_a,c.default_a,c.schedule_from,c.schedule_to,c.schedule_days,COALESCE(c.schedule_enforced,0),sc.chosen_a,COALESCE(sc.ignore_schedule,0),COALESCE(sc.sent,0)
FROM sessions s JOIN charge_points cp ON cp.id=s.cp_id LEFT JOIN cards c ON c.uid=s.uid LEFT JOIN session_current sc ON sc.session_id=s.id `

func scheduleOf(from, to, days sql.NullString, enforced bool) *Schedule {
	if !from.Valid || !to.Valid {
		return nil
	}
	h := &Schedule{From: from.String, To: to.String, Enforced: enforced}
	if days.Valid && days.String != "" {
		h.Days = strings.Split(days.String, ",")
	}
	return h
}

func loadJobs(ctx context.Context, q dbq, where string, args ...any) ([]CurrentJob, error) {
	return collect(func(r scanner) (j CurrentJob, err error) {
		var cpMax, cMax, cDef, chosen sql.NullInt64
		var from, to, days sql.NullString
		var enforced bool
		err = r.Scan(&j.SessionID, &j.Connector, &cpMax, &cMax, &cDef, &from, &to, &days, &enforced, &chosen, &j.Rule.IgnoreSchedule, &j.Sent)
		j.Rule.ChargerMax, j.Rule.CardMax, j.Rule.CardDefault, j.Rule.Chosen, j.Rule.Schedule = nullInt(cpMax), nullInt(cMax), nullInt(cDef), nullInt(chosen), scheduleOf(from, to, days, enforced)
		return
	})(q.QueryContext(ctx, jobSQL+where, args...))
}

// CurrentJobs lists the running sessions of a charger.
func (s *Store) CurrentJobs(ctx context.Context, cp string) ([]CurrentJob, error) {
	return loadJobs(ctx, s.r, `WHERE s.cp_id=? AND s.state='active' AND s.orphan_key='' AND s.connector_id>0 ORDER BY s.id`, cp)
}

// CurrentJob returns the rule of one session.
func (s *Store) CurrentJob(ctx context.Context, id int64) (CurrentJob, error) {
	return s.currentJob(ctx, s.r, id)
}

func (s *Store) currentJob(ctx context.Context, q dbq, id int64) (CurrentJob, error) {
	l, err := loadJobs(ctx, q, `WHERE s.id=?`, id)
	if err != nil {
		return CurrentJob{}, err
	}
	if len(l) == 0 {
		return CurrentJob{}, ErrNotFound
	}
	return l[0], nil
}

// RuleFor is the rule a session of a card on a charger would start with.
func (s *Store) RuleFor(ctx context.Context, cp, uid string) (Rule, error) {
	var r Rule
	var cpMax, cMax, cDef sql.NullInt64
	var from, to, days sql.NullString
	var enforced bool
	if err := s.r.QueryRowContext(ctx, `SELECT max_a FROM charge_points WHERE id=?`, cp).Scan(&cpMax); err != nil {
		return r, notFound(err)
	}
	err := s.r.QueryRowContext(ctx, `SELECT max_a,default_a,schedule_from,schedule_to,schedule_days,schedule_enforced FROM cards WHERE uid=?`, NormUID(uid)).Scan(&cMax, &cDef, &from, &to, &days, &enforced)
	if err != nil && err != sql.ErrNoRows {
		return r, err
	}
	r.ChargerMax, r.CardMax, r.CardDefault, r.Schedule = nullInt(cpMax), nullInt(cMax), nullInt(cDef), scheduleOf(from, to, days, enforced)
	return r, nil
}

// SaveCurrent stores the choice of a session and keeps the record of what was sent.
func (s *Store) SaveCurrent(ctx context.Context, id int64, chosen *int64, ignoreSchedule bool) error {
	_, err := s.w.ExecContext(ctx, `INSERT INTO session_current(session_id,chosen_a,ignore_schedule) VALUES(?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET chosen_a=excluded.chosen_a,ignore_schedule=excluded.ignore_schedule`, id, chosen, ignoreSchedule)
	return err
}

// SaveStopAfter stores the energy after which a session is stopped, null removes it.
func (s *Store) SaveStopAfter(ctx context.Context, id int64, wh *int64) error {
	_, err := s.w.ExecContext(ctx, `INSERT INTO session_current(session_id,stop_after_wh) VALUES(?,?)
		ON CONFLICT(session_id) DO UPDATE SET stop_after_wh=excluded.stop_after_wh`, id, wh)
	return err
}

// SetStopAfter changes it for a running session of a charger; only the backend acts on it, so nothing is sent.
func (s *Store) SetStopAfter(ctx context.Context, cp string, id int64, wh *int64) error {
	x, err := s.GetSession(ctx, id)
	if err != nil {
		return err
	}
	if x.CP != cp || x.State != "active" {
		return Conflict("The session is not running")
	}
	if wh == nil {
		return s.SaveStopAfter(ctx, id, nil)
	}
	if err := CheckStopAfter(*wh); err != nil {
		return err
	}
	if live, ok := s.RunningSession(ctx, cp, x.Connector); ok && live.ID == id {
		x = live
	}
	if *wh <= x.EnergyWh {
		return Bad("The session has already charged %.2f kWh", float64(x.EnergyWh)/1000)
	}
	return s.SaveStopAfter(ctx, id, wh)
}

// SetSent records whether the charger may hold a profile of the session.
func (s *Store) SetSent(ctx context.Context, id int64, sent bool) error {
	_, err := s.w.ExecContext(ctx, `INSERT INTO session_current(session_id,sent) VALUES(?,?) ON CONFLICT(session_id) DO UPDATE SET sent=excluded.sent`, id, sent)
	return err
}

// Phase is the last reading of one phase.
type Phase struct {
	Phase     string `json:"phase"`
	CurrentMA *int64 `json:"current_ma"`
	VoltageMV *int64 `json:"voltage_mv"`
}

func phases(i, u [3]sql.NullInt64) []Phase {
	var out []Phase
	for k := range i {
		if i[k].Valid || u[k].Valid {
			out = append(out, Phase{Phase: "L" + string(rune('1'+k)), CurrentMA: nullInt(i[k]), VoltageMV: nullInt(u[k])})
		}
	}
	return out
}

// lastPhases is the newest reading of a session that has phase values.
func lastPhases(ctx context.Context, q dbq, id int64) ([]Phase, error) {
	var i, u [3]sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT i1,i2,i3,u1,u2,u3 FROM meter_values WHERE session_id=? AND (i1 IS NOT NULL OR i2 IS NOT NULL OR i3 IS NOT NULL OR u1 IS NOT NULL OR u2 IS NOT NULL OR u3 IS NOT NULL)
		ORDER BY ts DESC LIMIT 1`, id).Scan(&i[0], &i[1], &i[2], &u[0], &u[1], &u[2])
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return phases(i, u), err
}

// fillLive adds the phases and, for a running session, the current to a session as it is shown live.
func (s *Store) fillLive(ctx context.Context, q dbq, x *Session) error {
	p, err := lastPhases(ctx, q, x.ID)
	if err != nil {
		return err
	}
	x.Phases = p
	var sa sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT stop_after_wh FROM session_current WHERE session_id=?`, x.ID).Scan(&sa); err != nil && err != sql.ErrNoRows {
		return err
	}
	x.StopAfterWh = nullInt(sa)
	if x.State != "active" {
		return nil
	}
	j, err := s.currentJob(ctx, q, x.ID)
	if err != nil {
		return err
	}
	c := j.Rule.View(s.Now(), s.Loc)
	x.Current = &c
	return nil
}
