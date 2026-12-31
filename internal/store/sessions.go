package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
)

type Session struct {
	ID              int64      `json:"id"`
	CP              string     `json:"charge_point"`
	CPName          string     `json:"charge_point_name"`
	Connector       int        `json:"connector"`
	UID             string     `json:"uid"`
	PersonID        *int64     `json:"person_id"`
	PersonName      string     `json:"person_name"`
	CardID          *int64     `json:"card_id"`
	CardLabel       string     `json:"card_label"`
	StartedAt       time.Time  `json:"started_at"`
	StoppedAt       *time.Time `json:"stopped_at"`
	MeterStartWh    *int64     `json:"meter_start_wh"`
	MeterStopWh     *int64     `json:"meter_stop_wh"`
	LastMeterWh     *int64     `json:"last_meter_wh"`
	LastMeterAt     *time.Time `json:"last_meter_at"`
	PowerW          *int64     `json:"power_w"`
	EnergyWh        int64      `json:"energy_wh"`
	RawWh           int64      `json:"-"` // from the charger's messages alone
	DurationS       int64      `json:"duration_s"`
	State           string     `json:"state"`
	StopReason      string     `json:"stop_reason"`
	StopUID         string     `json:"stop_uid"`
	NeedsReview     bool       `json:"needs_review"`
	ReviewReasons   []string   `json:"review_reasons"`
	Note            string     `json:"note"`
	GapBeforeWh     *int64     `json:"gap_before_wh"`
	PriceE4         *int64     `json:"price_e4"`
	PriceSource     string     `json:"price_source"`
	AmountCents     *int64     `json:"amount_cents"`
	Billed          bool       `json:"billed"`
	StatementID     *int64     `json:"statement_id"`
	StatementNumber string     `json:"statement_number"`
	Ignored         bool       `json:"ignored"`
	// energy that arrived after the session was billed (derived energy minus the frozen line)
	LateEnergyWh *int64 `json:"late_energy_wh"`
	// only filled where a session is shown live (charger view, overview, detail), never part of a fact or a hash
	Current *Current `json:"current,omitempty"`
	Phases  []Phase  `json:"phases,omitempty"`
	// the energy after which the backend stops the session; filled with them, not a fact either
	StopAfterWh *int64 `json:"stop_after_wh,omitempty"`

	tar       tariffCache // not shown: what the price was computed from
	costTotal int64       // Wh × price_e4 of costWh, unrounded; valid while AmountCents is set
	costWh    int64
}

type SessionFilter struct {
	Person   int64
	UID      string // the card UID the session was started with
	CP       string
	From, To *time.Time // [From, To)
	State    string
	Billed   *bool
	Review   *bool
	Limit    int
	Offset   int
}

type Totals struct {
	Count       int   `json:"count"`
	EnergyWh    int64 `json:"energy_wh"`
	AmountCents int64 `json:"amount_cents"`
	NoPrice     int   `json:"no_price"`
	Review      int   `json:"review"`
	DurationS   int64 `json:"duration_s"`
}

type SessionList struct {
	Items  []Session `json:"items"`
	Totals Totals    `json:"totals"`
}

const sessionSQL = `SELECT s.id,s.cp_id,COALESCE(cp.name,s.cp_id),s.connector_id,s.uid,s.person_id,COALESCE(p.name,''),c.id,COALESCE(NULLIF(COALESCE(o.label,c.label),''),s.uid),
 s.started_at,s.stopped_at,s.meter_start_wh,s.meter_stop_wh,s.last_meter_wh,s.last_meter_at,s.power_w,s.state,s.stop_reason,s.stop_uid,s.review,s.note,
 s.statement_id,COALESCE(st.number,''),si.price_e4,si.amount_cents,
 CASE WHEN s.orphan_key<>'' OR s.ignored=1 THEN NULL ELSE (SELECT COALESCE(q.meter_stop_wh,q.last_meter_wh)+COALESCE((SELECT SUM(MAX(0,i.meter_stop_wh-i.meter_start_wh)) FROM sessions i
  WHERE i.cp_id=s.cp_id AND i.connector_id IN (0,s.connector_id) AND i.ignored=1 AND i.meter_start_wh IS NOT NULL AND i.meter_stop_wh IS NOT NULL AND (i.started_at,i.id)>(q.started_at,q.id) AND (i.started_at,i.id)<(s.started_at,s.id)),0)
  FROM sessions q WHERE q.cp_id=s.cp_id AND q.connector_id IN (0,s.connector_id) AND q.ignored=0 AND (q.orphan_key='' OR q.meter_start_wh IS NOT NULL AND q.meter_stop_wh IS NOT NULL)
  AND (q.started_at,q.id)<(s.started_at,s.id) ORDER BY q.started_at DESC,q.id DESC LIMIT 1) END,s.energy_wh,s.raw_wh,si.raw_wh,s.ignored,s.tariff_wh,s.tariff_cost,s.tariff_start_e4
FROM sessions s JOIN charge_points cp ON cp.id=s.cp_id
LEFT JOIN people p ON p.id=s.person_id LEFT JOIN cards c ON c.uid=s.uid LEFT JOIN card_owners o ON o.id=s.owner_id
LEFT JOIN statements st ON st.id=s.statement_id
LEFT JOIN statement_items si ON si.statement_id=s.statement_id AND si.session_id=s.id `

func reviewList(r string) []string {
	if r == "" {
		return []string{}
	}
	return strings.Split(r, ",")
}

func scanSession(r interface{ Scan(...any) error }, pb *PriceBook, now time.Time) (Session, error) {
	var x Session
	var pid, cid, mstart, mstop, last, pw, stmt, e4, amt, prev, item, tstart sql.NullInt64
	var started string
	var stopped, lastAt sql.NullString
	var review string
	err := r.Scan(&x.ID, &x.CP, &x.CPName, &x.Connector, &x.UID, &pid, &x.PersonName, &cid, &x.CardLabel,
		&started, &stopped, &mstart, &mstop, &last, &lastAt, &pw, &x.State, &x.StopReason, &x.StopUID, &review, &x.Note,
		&stmt, &x.StatementNumber, &e4, &amt, &prev, &x.EnergyWh, &x.RawWh, &item, &x.Ignored, &x.tar.wh, &x.tar.cost, &tstart)
	if err != nil {
		return x, err
	}
	x.PersonID, x.CardID, x.MeterStartWh, x.MeterStopWh, x.LastMeterWh, x.PowerW, x.StatementID = nullInt(pid), nullInt(cid), nullInt(mstart), nullInt(mstop), nullInt(last), nullInt(pw), nullInt(stmt)
	x.StartedAt, x.StoppedAt, x.LastMeterAt = pt(started), ptp(stopped), ptp(lastAt)
	x.ReviewReasons, x.NeedsReview = reviewList(review), review != ""
	x.Billed = stmt.Valid
	x.tar.start = nullInt(tstart)
	if item.Valid && item.Int64 != x.RawWh { // compared before corrections, so a correction cannot hide a later real stop
		w := x.RawWh - item.Int64
		x.LateEnergyWh = &w
	}
	if mstart.Valid && prev.Valid && !x.Ignored && mstart.Int64-prev.Int64 > 100 {
		g := mstart.Int64 - prev.Int64
		x.GapBeforeWh = &g
	}
	endT := now
	if x.StoppedAt != nil {
		endT = *x.StoppedAt
	}
	if d := int64(endT.Sub(x.StartedAt).Seconds()); d > 0 {
		x.DurationS = d
	}
	if x.State != "active" {
		x.PowerW = nil
	}
	if x.Billed {
		if e4.Valid {
			x.PriceE4, x.PriceSource = &e4.Int64, "statement"
			x.AmountCents = &amt.Int64
		}
	} else if p := pb.price(x.CardID, x.PersonID, x.StartedAt, x.EnergyWh, x.tar); p.e4 != nil {
		x.PriceE4, x.PriceSource, x.AmountCents, x.costTotal, x.costWh = p.e4, p.source, p.cents, p.total, x.EnergyWh
	}
	return x, nil
}

func (f SessionFilter) where() (string, []any) {
	var w []string
	var a []any
	if f.Person < 0 {
		w = append(w, "s.person_id IS NULL AND s.ignored=0")
	} else if f.Person > 0 {
		w, a = append(w, "s.person_id=?"), append(a, f.Person)
	}
	if f.UID != "" {
		w, a = append(w, "s.uid=?"), append(a, NormUID(f.UID))
	}
	if f.CP != "" {
		w, a = append(w, "s.cp_id=?"), append(a, f.CP)
	}
	if f.From != nil {
		w, a = append(w, "s.started_at>=?"), append(a, ts(*f.From))
	}
	if f.To != nil {
		w, a = append(w, "s.started_at<?"), append(a, ts(*f.To))
	}
	if f.State == "ignored" {
		w = append(w, "s.ignored=1")
	} else if f.State != "" {
		w, a = append(w, "s.state=?"), append(a, f.State)
	}
	if f.Billed != nil {
		if *f.Billed {
			w = append(w, "s.statement_id IS NOT NULL")
		} else {
			w = append(w, "s.statement_id IS NULL")
		}
	}
	if f.Review != nil {
		if *f.Review { // the same sessions the warnings count, see Attention
			w = append(w, "s.review<>'' AND s.ignored=0 AND s.statement_id IS NULL")
		} else {
			w = append(w, "s.review=''")
		}
	}
	if len(w) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(w, " AND "), a
}

// Sessions returns the filtered, newest-first page plus totals over the whole filter.
func (s *Store) Sessions(ctx context.Context, f SessionFilter) (SessionList, error) {
	all, err := s.All(ctx, f)
	if err != nil {
		return SessionList{}, err
	}
	var t Totals
	for _, x := range all {
		t.Count++
		t.EnergyWh += x.EnergyWh
		t.DurationS += x.DurationS
		if x.AmountCents != nil {
			t.AmountCents += *x.AmountCents
		} else {
			t.NoPrice++
		}
		if r, _, _ := x.Attention(); r {
			t.Review++
		}
	}
	lim := f.Limit
	if lim <= 0 {
		lim = 100
	}
	if lim > 1000 {
		lim = 1000
	}
	if f.Offset > len(all) {
		f.Offset = len(all)
	}
	end := min(len(all), f.Offset+lim)
	return SessionList{Items: all[f.Offset:end], Totals: t}, nil
}

// All returns every matching session, newest first (exports, overview).
func (s *Store) All(ctx context.Context, f SessionFilter) ([]Session, error) {
	return s.sessionsQ(ctx, s.r, f)
}

func (s *Store) sessionsQ(ctx context.Context, q dbq, f SessionFilter) ([]Session, error) {
	pb, err := loadPrices(ctx, q)
	if err != nil {
		return nil, err
	}
	w, a := f.where()
	return collect(func(r scanner) (Session, error) { return scanSession(r, pb, s.Now()) })(q.QueryContext(ctx, sessionSQL+w+` ORDER BY s.started_at DESC,s.id DESC`, a...))
}

func (s *Store) GetSession(ctx context.Context, id int64) (Session, error) {
	return s.getSession(ctx, s.r, id)
}

func (s *Store) getSession(ctx context.Context, q dbq, id int64) (Session, error) {
	pb, err := loadPrices(ctx, q)
	if err != nil {
		return Session{}, err
	}
	x, err := scanSession(q.QueryRowContext(ctx, sessionSQL+`WHERE s.id=?`, id), pb, s.Now())
	return x, notFound(err)
}

type MeterPoint struct {
	TS        time.Time `json:"ts"`
	EnergyWh  int64     `json:"energy_wh"`
	PowerW    *int64    `json:"power_w"`
	CurrentMA []*int64  `json:"current_ma,omitempty"` // per phase, null = unknown
	VoltageMV []*int64  `json:"voltage_mv,omitempty"`
}

type SessionDetail struct {
	Session
	Version string `json:"version"` // what an edit must send back: it fails if the session changed since
	// what the charger reported where a correction replaces it (null: nothing was reported); only the overridden values are listed
	Reported    map[string]any `json:"reported"`
	OverlapNote string         `json:"overlap_note"` // which neighbour a hard overlap collides with
	Meter       []MeterPoint   `json:"meter_values"`
	Messages    []LogEntry     `json:"messages"`
	Changes     []Change       `json:"changes"`
}

func (s *Store) SessionDetail(ctx context.Context, id int64) (SessionDetail, error) {
	rt, err := s.r.BeginTx(ctx, nil) // one snapshot: the version belongs to exactly the values shown
	if err != nil {
		return SessionDetail{}, err
	}
	defer rt.Rollback()
	x, err := s.getSession(ctx, rt, id)
	if err != nil {
		return SessionDetail{}, err
	}
	d := SessionDetail{Session: x, Meter: []MeterPoint{}}
	if err := s.fillLive(ctx, rt, &d.Session); err != nil {
		return d, err
	}
	f, _, err := s.loadFacts(ctx, rt, id)
	if err != nil {
		return d, err
	}
	dv := derive(f)
	if d.Version, err = s.version(ctx, rt, id, dv); err != nil {
		return d, err
	}
	d.OverlapNote, d.Reported = dv.OverlapNote, reported(f, dv)
	pts, err := collect(func(r scanner) (m MeterPoint, err error) {
		var t string
		var p sql.NullInt64
		var i, u [3]sql.NullInt64
		err = r.Scan(&t, &m.EnergyWh, &p, &i[0], &i[1], &i[2], &u[0], &u[1], &u[2])
		m.TS, m.PowerW = pt(t), nullInt(p)
		m.CurrentMA, m.VoltageMV = triple(i), triple(u)
		return
	})(rt.QueryContext(ctx, `SELECT ts,COALESCE(energy_wh,-1),power_w,i1,i2,i3,u1,u2,u3 FROM meter_values WHERE session_id=? ORDER BY ts`, id))
	if err != nil {
		return d, err
	}
	for _, m := range pts {
		if n := len(d.Meter); m.PowerW == nil && n > 0 && m.EnergyWh >= d.Meter[n-1].EnergyWh && d.Meter[n-1].EnergyWh >= 0 {
			if dt := m.TS.Sub(d.Meter[n-1].TS).Seconds(); dt > 0 {
				w := int64(float64(m.EnergyWh-d.Meter[n-1].EnergyWh)*3600/dt + 0.5)
				m.PowerW = &w
			}
		}
		d.Meter = append(d.Meter, m)
	}
	d.Messages = []LogEntry{}
	logs, err := ids(ctx, rt, `SELECT start_log_id FROM sessions WHERE id=? UNION SELECT log_id FROM session_stops WHERE session_id=? ORDER BY 1`, id, id)
	if err != nil {
		return d, err
	}
	for _, lid := range logs {
		if lid == 0 {
			continue
		}
		// the call and its answer share the message id; the answer is the next frame
		l, err := scanLog(rt.QueryContext(ctx, `SELECT id,ts,cp_id,dir,action,message_id,payload FROM ocpp_log
			WHERE id=? OR id=(SELECT MIN(o.id) FROM ocpp_log o, ocpp_log i WHERE i.id=? AND o.cp_id=i.cp_id AND o.message_id=i.message_id AND o.dir='out' AND o.id>i.id) ORDER BY id`, lid, lid))
		if err != nil {
			return d, err
		}
		d.Messages = append(d.Messages, l...)
	}
	d.Changes, err = s.changes(ctx, rt, "session", itoa(id), 100)
	return d, err
}

func itoa(i int64) string { return strconv.FormatInt(i, 10) }

// reported lists the values a correction replaces, as the charger's messages alone give them.
func reported(f Facts, now Derived) map[string]any {
	f0 := f
	f0.Corr = Corr{}
	raw := derive(f0)
	out := map[string]any{}
	if f.Corr.Start != nil && !f.Corr.Start.Equal(raw.Start) {
		out["started_at"] = raw.Start
	}
	if f.Corr.End != nil && now.State != "active" && (raw.End == nil || !f.Corr.End.Equal(*raw.End)) {
		out["stopped_at"] = raw.End
	}
	if f.Corr.MeterStart != nil && (raw.MeterStart == nil || *raw.MeterStart != *f.Corr.MeterStart) {
		out["meter_start_wh"] = raw.MeterStart
	}
	if f.Corr.MeterStop != nil && now.State != "active" && (raw.MeterStop == nil || *raw.MeterStop != *f.Corr.MeterStop) {
		out["meter_stop_wh"] = raw.MeterStop
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// triple is the three phase values of a reading; nil when it has none.
func triple(v [3]sql.NullInt64) []*int64 {
	if !v[0].Valid && !v[1].Valid && !v[2].Valid {
		return nil
	}
	return []*int64{nullInt(v[0]), nullInt(v[1]), nullInt(v[2])}
}
