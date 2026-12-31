package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

func plausible(t, now time.Time) bool {
	return t.Year() >= 2020 && t.Before(now.Add(24*time.Hour))
}

// normTS replaces missing or implausible (unsynced clock) timestamps by the receive time.
func normTS(t time.Time, has bool, now time.Time) (time.Time, bool) {
	if !has || !plausible(t, now) {
		return now, true
	}
	return t.UTC().Truncate(time.Second), false
}

func newID(ctx context.Context, tx *sql.Tx, now time.Time) (int64, error) {
	id := int64(now.Sub(idEpoch) / time.Second)
	for {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE id=?`, id).Scan(&n); err != nil {
			return 0, err
		}
		if n == 0 {
			return id, nil
		}
		id++
	}
}

// ids2 collects two text columns and ids one integer column, so loops can issue further statements afterwards.
func ids2(ctx context.Context, q dbq, query string, args ...any) ([][2]string, error) {
	return collect(func(r scanner) (c [2]string, err error) { err = r.Scan(&c[0], &c[1]); return })(q.QueryContext(ctx, query, args...))
}

func ids(ctx context.Context, q dbq, query string, args ...any) ([]int64, error) {
	return collect(func(r scanner) (i int64, err error) { err = r.Scan(&i); return })(q.QueryContext(ctx, query, args...))
}

// rederive recomputes the cached values of a session from its facts and corrections, and of the sessions it can change:
// its neighbours (the one that is ended or limited by it, and the one before it) at its old and at its new position, and, when
// its place among the others changed, the ones a billed range may touch. It is the only writer of the cache columns.
func (s *Store) rederive(ctx context.Context, tx *sql.Tx, id int64) (Derived, error) {
	around0, err := s.around(ctx, tx, id)
	if err != nil {
		return Derived{}, err
	}
	cp, place0, err := s.place(ctx, tx, id)
	if err != nil {
		return Derived{}, err
	}
	d, err := s.derive1(ctx, tx, id)
	if err != nil {
		return d, err
	}
	around1, err := s.around(ctx, tx, id)
	if err != nil {
		return d, err
	}
	for _, o := range append(around0, around1...) {
		if o != id {
			if _, err := s.derive1(ctx, tx, o); err != nil {
				return d, err
			}
		}
	}
	_, place1, err := s.place(ctx, tx, id)
	if err != nil || place0 == place1 {
		return d, err
	}
	return d, s.deriveOpen(ctx, tx, cp, id)
}

// place is what the billed-range rule of other sessions sees of this one: its order, its start reading and whether it counts.
func (s *Store) place(ctx context.Context, tx *sql.Tx, id int64) (cp, key string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT cp_id,started_at||'|'||COALESCE(meter_start_wh,'')||'|'||ignored FROM sessions WHERE id=?`, id).Scan(&cp, &key)
	return
}

// deriveOpen derives the finished sessions of a charger, neither billed nor ignored, that a change of a billed session, of the
// order or of an ignore flag can block or release: those that are blocked now and those whose range touches a billed one,
// whether or not the register restarted in between (loadFacts decides that).
func (s *Store) deriveOpen(ctx context.Context, tx *sql.Tx, cp string, except int64) error {
	type span struct{ start, stop int64 }
	billed, err := collect(func(r scanner) (x span, err error) {
		err = r.Scan(&x.start, &x.stop)
		return
	})(tx.QueryContext(ctx, `SELECT meter_start_wh,meter_stop_wh FROM sessions WHERE cp_id=? AND statement_id IS NOT NULL AND ignored=0 AND meter_start_wh>0`, cp))
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,COALESCE(meter_start_wh,0),COALESCE(meter_stop_wh,0),review LIKE '%overlap%' FROM sessions
        WHERE cp_id=? AND statement_id IS NULL AND ignored=0 AND state<>'active' AND id<>? AND (? OR review LIKE '%overlap%') ORDER BY started_at,id`, cp, except, len(billed) > 0)
	if err != nil {
		return err
	}
	defer rows.Close()
	var list []int64
	for rows.Next() {
		var id, start, stop int64
		var blocked bool
		if err := rows.Scan(&id, &start, &stop, &blocked); err != nil {
			return err
		}
		if blocked {
			list = append(list, id)
			continue
		}
		for _, b := range billed {
			if b.start <= start && b.stop > start+tolerance || b.start > start-tolerance && b.start < stop-tolerance {
				list = append(list, id)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, o := range list {
		if _, err := s.derive1(ctx, tx, o); err != nil {
			return err
		}
	}
	return nil
}

// around lists the sessions right before and right after this one on its connector, ignored ones included (they still end
// the one before them) and the nearest ones that are not (they are the boundary).
func (s *Store) around(ctx context.Context, tx *sql.Tx, id int64) ([]int64, error) {
	var out []int64
	for _, q := range []string{
		`SELECT n.id FROM sessions s JOIN sessions n ON n.cp_id=s.cp_id AND n.connector_id=s.connector_id AND n.orphan_key='' AND (n.started_at>s.started_at OR n.started_at=s.started_at AND n.id>s.id) WHERE s.id=? AND s.orphan_key='' ORDER BY n.started_at,n.id LIMIT 1`,
		`SELECT n.id FROM sessions s JOIN sessions n ON n.cp_id=s.cp_id AND n.connector_id=s.connector_id AND n.orphan_key='' AND n.ignored=0 AND (n.started_at>s.started_at OR n.started_at=s.started_at AND n.id>s.id) WHERE s.id=? AND s.orphan_key='' ORDER BY n.started_at,n.id LIMIT 1`,
		`SELECT p.id FROM sessions s JOIN sessions p ON p.cp_id=s.cp_id AND p.connector_id=s.connector_id AND p.orphan_key='' AND (p.started_at<s.started_at OR p.started_at=s.started_at AND p.id<s.id) WHERE s.id=? AND s.orphan_key='' ORDER BY p.started_at DESC,p.id DESC LIMIT 1`,
		`SELECT p.id FROM sessions s JOIN sessions p ON p.cp_id=s.cp_id AND p.connector_id=s.connector_id AND p.orphan_key='' AND p.ignored=0 AND (p.started_at<s.started_at OR p.started_at=s.started_at AND p.id<s.id) WHERE s.id=? AND s.orphan_key='' ORDER BY p.started_at DESC,p.id DESC LIMIT 1`,
	} {
		l, err := ids(ctx, tx, q, id)
		if err != nil {
			return nil, err
		}
		out = append(out, l...)
	}
	return out, nil
}

type cached struct {
	uid, state, stop, changed, review, evReview, evLate string
	energy                                              int64
	stmt, owner                                         sql.NullInt64
}

// loadFacts reads what derive needs: the facts, the corrections, the neighbour and the card owner at the effective start.
func (s *Store) loadFacts(ctx context.Context, q dbq, id int64) (Facts, cached, error) {
	var f Facts
	var c cached
	var cp, start, orphan string
	var conn int
	var bad, late bool
	var lostAt sql.NullString
	var ms, energy sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT cp_id,connector_id,uid,start_at,start_bad,meter_start_rep,orphan_key,lost_at,late,statement_id,state,COALESCE(stopped_at,''),energy_wh,changed_at,review,ev_review,ev_late
		FROM sessions WHERE id=?`, id).Scan(&cp, &conn, &c.uid, &start, &bad, &ms, &orphan, &lostAt, &late, &c.stmt, &c.state, &c.stop, &energy, &c.changed, &c.review, &c.evReview, &c.evLate); err != nil {
		return f, c, err
	}
	c.energy = energy.Int64
	f.Orphan, f.Start, f.StartBad, f.MeterStart, f.Late = orphan != "", pt(start), bad, nullInt(ms), late
	var err error
	f.Stops, err = collect(func(r scanner) (x Stop, err error) {
		var at string
		var m sql.NullInt64
		err = r.Scan(&at, &x.Bad, &m, &x.Reason, &x.UID)
		x.At, x.Meter = pt(at), nullInt(m)
		return
	})(q.QueryContext(ctx, `SELECT at,bad,meter_wh,reason,uid FROM session_stops WHERE session_id=?`, id))
	if err != nil {
		return f, c, err
	}
	f.Readings, err = collect(func(r scanner) (x Reading, err error) {
		var t string
		var e, p sql.NullInt64
		err = r.Scan(&t, &e, &p)
		return Reading{At: pt(t), Wh: e.Int64, HasWh: e.Valid, PowerW: nullInt(p)}, err
	})(q.QueryContext(ctx, `SELECT ts,energy_wh,power_w FROM meter_values WHERE session_id=?`, id))
	if err != nil {
		return f, c, err
	}
	if lostAt.Valid { // a lost stop is only a guess: any fact received afterwards takes it back
		var n int
		err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM meter_values WHERE session_id=? AND received_at>?)+(SELECT count(*) FROM session_stops WHERE session_id=? AND received_at>?)`,
			id, lostAt.String, id, lostAt.String).Scan(&n)
		if err != nil {
			return f, c, err
		}
		f.Lost = n == 0
	}
	var cm, cn, cpid, assigned sql.NullInt64
	var cs, ce sql.NullString
	err = q.QueryRowContext(ctx, `SELECT set_person,person_id,owner_id,note,start_at,end_at,meter_start,meter_stop,ignored,reviewed_fp FROM corrections WHERE session_id=?`, id).
		Scan(&f.Corr.SetPerson, &cpid, &assigned, &f.Corr.Note, &cs, &ce, &cm, &cn, &f.Corr.Ignored, &f.Corr.ReviewedFP)
	if err != nil && err != sql.ErrNoRows {
		return f, c, err
	}
	f.Corr.Person, f.Corr.Start, f.Corr.End, f.Corr.MeterStart, f.Corr.MeterStop = nullInt(cpid), ptp(cs), ptp(ce), nullInt(cm), nullInt(cn)
	eff := f.Start // everything below uses the start the operator corrected it to
	if f.Corr.Start != nil {
		eff = *f.Corr.Start
	}
	if orphan == "" {
		rows, err := q.QueryContext(ctx, `SELECT ignored,meter_start_wh FROM sessions WHERE cp_id=? AND connector_id=? AND orphan_key='' AND id<>? AND (started_at>? OR started_at=? AND id>?)
			ORDER BY started_at,id`, cp, conn, id, ts(eff), ts(eff), id)
		if err != nil {
			return f, c, err
		}
		for rows.Next() { // the first one ends this session, the first one that is not ignored limits it
			var ign bool
			var nm sql.NullInt64
			if err := rows.Scan(&ign, &nm); err != nil {
				rows.Close()
				return f, c, err
			}
			if f.Next == nil {
				f.Next = &NextSession{}
			}
			if !ign {
				f.Next.MeterStart = nullInt(nm)
				break
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return f, c, err
		}
	}
	es := f.Corr.MeterStart
	if es == nil {
		es = f.MeterStart
	}
	if es != nil && *es > 0 {
		if err := frozenRanges(ctx, q, &f, cp, conn, id, ts(eff), *es); err != nil {
			return f, c, err
		}
	}
	if c.uid != "" {
		var pid sql.NullInt64
		// The current period precedes any new assignment within the clock allowance.
		err := q.QueryRowContext(ctx, `SELECT id,person_id FROM card_owners WHERE uid=? AND from_at<=? AND (until_at IS NULL OR until_at>?)
            ORDER BY from_at LIMIT 1`, c.uid, ts(eff.Add(clockSkew)), ts(eff)).Scan(&c.owner, &pid)
		if err != nil && err != sql.ErrNoRows {
			return f, c, err
		}
		f.Person = nullInt(pid)
	}
	if !c.owner.Valid {
		c.owner = assigned
	}
	return f, c, nil
}

// Walk outwards from the effective position, which may have moved before the cache is updated.
// Only a physical connector can supply a restart marker, even when either endpoint is an orphan.
func frozenRanges(ctx context.Context, q dbq, f *Facts, cp string, conn int, id int64, at string, start int64) error {
	var anyBilled bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE cp_id=? AND statement_id IS NOT NULL)`, cp).Scan(&anyBilled); err != nil || !anyBilled {
		return err
	}
	type reading struct {
		conn        int
		start, stop int64
		number      string
	}
	split := 0
	list, err := collect(func(r scanner) (x reading, err error) {
		var earlier bool
		err = r.Scan(&earlier, &x.conn, &x.start, &x.stop, &x.number)
		if earlier {
			split++
		}
		return
	})(q.QueryContext(ctx, `SELECT (s.started_at,s.id)<(?,?),s.connector_id,s.meter_start_wh,COALESCE(s.meter_stop_wh,0),COALESCE(st.number,'')
        FROM sessions s LEFT JOIN statements st ON st.id=s.statement_id
        WHERE s.cp_id=? AND s.id<>? AND s.ignored=0 AND s.meter_start_wh>0 AND (?=0 OR s.connector_id IN (0,?))
        ORDER BY s.started_at,s.id`, at, id, cp, id, conn, conn))
	if err != nil {
		return err
	}
	high := map[int]int64{}
	for i := split - 1; i >= 0; i-- {
		x := list[i]
		if x.number != "" && x.start <= start && high[max(conn, x.conn)] <= start && (f.Frozen == nil || x.stop > f.Frozen.End) {
			f.Frozen = &Frozen{x.stop, x.number}
		}
		if x.conn != 0 {
			high[x.conn] = max(high[x.conn], x.start)
		}
	}
	clear(high)
	for _, x := range list[split:] {
		if x.number != "" && x.start > start-tolerance && high[max(conn, x.conn)] <= x.start && (f.FrozenNext == nil || x.start < f.FrozenNext.End) {
			f.FrozenNext = &Frozen{x.start, x.number}
		}
		if x.conn != 0 {
			high[x.conn] = max(high[x.conn], x.start)
		}
	}
	return nil
}

// derive1 writes the cache columns of one session. A billed session is frozen: only raw_wh follows the facts, from which
// the late energy shown on the session and the statement results.
func (s *Store) derive1(ctx context.Context, tx *sql.Tx, id int64) (Derived, error) {
	f, c, err := s.loadFacts(ctx, tx, id)
	if err != nil {
		return Derived{}, err
	}
	d := derive(f)
	t := s.touched[id]
	if t == nil {
		t = &touch{review: c.review, evReview: c.evReview}
		s.touched[id] = t
	}
	t.fp, t.final, t.billed = d.Ver, d.Review, c.stmt.Valid
	if c.stmt.Valid {
		_, err := tx.ExecContext(ctx, `UPDATE sessions SET raw_wh=? WHERE id=?`, d.Raw, id)
		return d, err
	}
	now := s.Now()
	tw, tc, ts4, err := tariffOf(ctx, tx, f, d)
	if err != nil {
		return d, err
	}
	changed := c.changed
	if d.State != c.state || nts2(d.End) != c.stop || d.Energy != c.energy {
		changed = ts(now)
	}
	_, err = tx.ExecContext(ctx, `UPDATE sessions SET state=?,started_at=?,stopped_at=?,meter_start_wh=?,meter_stop_wh=?,last_meter_wh=?,last_meter_at=?,power_w=?,stop_reason=?,stop_uid=?,
		review=?,note=?,energy_wh=?,raw_wh=?,person_id=?,owner_id=?,ignored=?,changed_at=?,tariff_wh=?,tariff_cost=?,tariff_start_e4=? WHERE id=?`,
		d.State, ts(d.Start), nts(d.End), d.MeterStart, d.MeterStop, d.Last, nts(d.LastAt), d.PowerW, d.Reason, d.StopUID, d.Review, d.Note, d.Energy, d.Raw, d.Person, c.owner, d.Ignored, changed, tw, tc, ts4, id)
	return d, err
}

// touch remembers what a session looked like when a transaction first derived it: events are decided once, at the end,
// from that state and the final one, so an intermediate state never produces a notification.
type touch struct {
	review, evReview, fp, final string
	billed                      bool
}

// flushEvents announces, per touched session: a new review (not for billed sessions), or energy that arrived after billing
// (once per statement). Sessions and announcement keys survive event pruning.
func (s *Store) flushEvents(ctx context.Context, tx *sql.Tx) error {
	list := make([]int64, 0, len(s.touched))
	for id := range s.touched {
		list = append(list, id)
	}
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	now := s.Now()
	pb, err := loadPrices(ctx, tx)
	if err != nil {
		return err
	}
	for _, id := range list {
		t := s.touched[id]
		if err := s.gapEvent(ctx, tx, pb, id); err != nil {
			return err
		}
		if !t.billed {
			if key := fmt.Sprintf("review:%d:%s", id, t.fp); t.final != "" && t.final != t.review && key != t.evReview {
				if _, err := tx.ExecContext(ctx, `UPDATE sessions SET ev_review=? WHERE id=?`, key, id); err != nil {
					return err
				}
				if err := s.sessionEvent(ctx, tx, "session.needs_review", id, now, key); err != nil {
					return err
				}
			}
			continue
		}
		var stmt, raw, item int64
		var evLate string
		if err := tx.QueryRowContext(ctx, `SELECT s.statement_id,s.raw_wh,s.ev_late,si.raw_wh FROM sessions s JOIN statement_items si ON si.statement_id=s.statement_id AND si.session_id=s.id WHERE s.id=?`, id).Scan(&stmt, &raw, &evLate, &item); err != nil {
			continue
		}
		if key := fmt.Sprintf("late:%d:%d", id, stmt); raw != item && key != evLate {
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET ev_late=? WHERE id=?`, key, id); err != nil {
				return err
			}
			if err := s.sessionEvent(ctx, tx, "session.needs_review", id, now, key, map[string]any{"reasons": "energy arrived after billing"}); err != nil {
				return err
			}
		}
	}
	return nil
}

func nts2(t *time.Time) string {
	if t == nil {
		return ""
	}
	return ts(*t)
}

type StartIn struct {
	CP         string
	Connector  int
	UID        string
	MeterStart int64
	NoMeter    bool // meterStart missing or unusable: the session is flagged
	TS         time.Time
	HasTS      bool
	LogID      int64
}

type StartOut struct {
	ID   int64
	Auth AuthResult
}

// StartSession always stores the session, even when the card is not accepted (energy may already flow).
func (s *Store) StartSession(ctx context.Context, in StartIn) (StartOut, error) {
	var out StartOut
	in.UID = NormUID(in.UID)
	if in.Connector < 1 {
		in.Connector = 1
	}
	in.NoMeter = in.NoMeter || in.MeterStart < 0 // a negative register is as good as none
	err := s.tx(ctx, func(tx *sql.Tx) error {
		now := s.Now()
		start, bad := normTS(in.TS, in.HasTS, now)
		at := now
		if !bad && start.Before(now) {
			at = start // a replayed start is judged as of its time: the card may have expired since
		}
		a, err := s.authorize(ctx, tx, in.UID, at)
		if err != nil {
			return err
		}
		out.Auth = a
		reported, m := "", "-"
		if in.HasTS {
			reported = ts(in.TS)
		}
		var meter any
		if !in.NoMeter {
			meter, m = in.MeterStart, strconv.FormatInt(in.MeterStart, 10)
		}
		key := fmt.Sprintf("%s|%d|%s|%s|%s", in.CP, in.Connector, in.UID, reported, m)
		if reported == "" {
			// without a timestamp only a still active session counts as a retransmission
			if err := tx.QueryRowContext(ctx, `SELECT id FROM sessions WHERE start_key LIKE ? AND state='active'`, key+"|%").Scan(&out.ID); err == nil {
				return nil
			}
			key += "|" + ts(now)
		} else if err := tx.QueryRowContext(ctx, `SELECT id FROM sessions WHERE start_key=?`, key).Scan(&out.ID); err == nil {
			return nil
		}
		if !bad { // a clock that runs more than a week behind the charger's newest session while it is connected
			var newest, conn sql.NullString
			_ = tx.QueryRowContext(ctx, `SELECT (SELECT MAX(start_at) FROM sessions WHERE cp_id=? AND orphan_key=''),connected_at FROM charge_points WHERE id=?`, in.CP, in.CP).Scan(&newest, &conn)
			if newest.Valid && conn.Valid && pt(conn.String).Before(now.Add(-10*time.Minute)) && start.Before(pt(newest.String).AddDate(0, 0, -7)) {
				start, bad = now, true
			}
		}
		id, err := newID(ctx, tx, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(id,cp_id,connector_id,uid,start_at,start_bad,meter_start_rep,start_key,received_at,start_log_id,started_at,changed_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, in.CP, in.Connector, in.UID, ts(start), bad, meter, key, ts(now), in.LogID, ts(start), ts(now)); err != nil {
			return err
		}
		if a.Status != "Accepted" {
			if err := noteRejected(ctx, tx, in.UID, in.CP, a.Reason, now); err != nil {
				return err
			}
		}
		out.ID = id
		if _, err := s.rederive(ctx, tx, id); err != nil {
			return err
		}
		return s.sessionEvent(ctx, tx, "session.started", id, start, "")
	})
	return out, err
}

type Sample struct {
	TS       time.Time
	HasTS    bool
	EnergyWh *int64
	PowerW   *int64
	// per phase in mA / mV, nil = not reported; they are no facts of a session
	CurrentMA [3]*int64
	VoltageMV [3]*int64
}

func (d Sample) hasPhases() bool {
	for k := range d.CurrentMA {
		if d.CurrentMA[k] != nil || d.VoltageMV[k] != nil {
			return true
		}
	}
	return false
}

type StopIn struct {
	CP        string
	TxID      int64
	NoTx      bool // transactionId missing or unusable: handled like an unknown transaction
	MeterStop int64
	NoMeter   bool // meterStop missing or unusable
	TS        time.Time
	HasTS     bool
	UID       string
	Reason    string
	Data      []Sample
	LogID     int64
}

// storeSamples appends readings exactly as reported; repeats change nothing (the larger value wins, which is order independent).
func storeSamples(ctx context.Context, tx *sql.Tx, id int64, data []Sample, now time.Time) error {
	for _, d := range data {
		if d.EnergyWh != nil && *d.EnergyWh < 0 || d.PowerW != nil && *d.PowerW < 0 || d.EnergyWh == nil && d.PowerW == nil && !d.hasPhases() {
			continue
		}
		t, _ := normTS(d.TS, d.HasTS, now)
		if d.EnergyWh == nil && d.PowerW == nil { // phase values only complete a reading that exists, they never make one
			if _, err := tx.ExecContext(ctx, `UPDATE meter_values SET i1=COALESCE(?,i1),i2=COALESCE(?,i2),i3=COALESCE(?,i3),u1=COALESCE(?,u1),u2=COALESCE(?,u2),u3=COALESCE(?,u3) WHERE session_id=? AND ts=?`,
				d.CurrentMA[0], d.CurrentMA[1], d.CurrentMA[2], d.VoltageMV[0], d.VoltageMV[1], d.VoltageMV[2], id, ts(t)); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO meter_values(session_id,ts,energy_wh,power_w,received_at,i1,i2,i3,u1,u2,u3) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(session_id,ts) DO UPDATE SET
			i1=COALESCE(excluded.i1,i1),i2=COALESCE(excluded.i2,i2),i3=COALESCE(excluded.i3,i3),u1=COALESCE(excluded.u1,u1),u2=COALESCE(excluded.u2,u2),u3=COALESCE(excluded.u3,u3),
			received_at=CASE WHEN (excluded.energy_wh IS NOT NULL AND (energy_wh IS NULL OR excluded.energy_wh>energy_wh)) OR (excluded.power_w IS NOT NULL AND (power_w IS NULL OR excluded.power_w>power_w)) THEN excluded.received_at ELSE received_at END,
			energy_wh=CASE WHEN energy_wh IS NULL OR excluded.energy_wh>energy_wh THEN excluded.energy_wh ELSE energy_wh END,
			power_w=CASE WHEN power_w IS NULL OR excluded.power_w>power_w THEN excluded.power_w ELSE power_w END`, id, ts(t), d.EnergyWh, d.PowerW, ts(now),
			d.CurrentMA[0], d.CurrentMA[1], d.CurrentMA[2], d.VoltageMV[0], d.VoltageMV[1], d.VoltageMV[2]); err != nil {
			return err
		}
	}
	return nil
}

// StopSession only appends the stop; unknown transactions become sessions to review. A reported stop (charger, id, time,
// meter, card, reason) is one fact: a repetition is recognized before any fallback, whichever session the first one reached.
func (s *Store) StopSession(ctx context.Context, in StopIn) error {
	in.UID = NormUID(in.UID)
	if in.Reason == "" {
		in.Reason = "Local"
	}
	in.NoMeter = in.NoMeter || in.MeterStop < 0
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.Now()
		stop, bad := normTS(in.TS, in.HasTS, now)
		reported, txid, m := "", "-", "-"
		if in.HasTS {
			reported = ts(in.TS)
		}
		if !in.NoTx {
			txid = strconv.FormatInt(in.TxID, 10)
		}
		var meter any
		if !in.NoMeter {
			meter, m = in.MeterStop, strconv.FormatInt(in.MeterStop, 10)
		}
		key := strings.Join([]string{in.CP, txid, reported, m, in.UID, in.Reason}, "|")
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT session_id FROM session_stops WHERE report_key=?`, key).Scan(&id); err != nil && err != sql.ErrNoRows {
			return err
		}
		if id == 0 && !in.NoTx {
			err := tx.QueryRowContext(ctx, `SELECT id FROM sessions WHERE id=? AND cp_id=? AND orphan_key=''`, in.TxID, in.CP).Scan(&id)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if err == sql.ErrNoRows && (in.TxID == 0 || in.TxID == -1) {
				open, err := ids(ctx, tx, `SELECT id FROM sessions WHERE cp_id=? AND state='active' AND started_at<=?`, in.CP, ts(stop))
				if err != nil {
					return err
				}
				if len(open) == 1 {
					id = open[0]
				}
			}
		}
		if id == 0 {
			var err error
			if id, err = s.orphan(ctx, tx, in, key, stop, bad, now); err != nil || id == 0 {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO session_stops(session_id,at,reported,bad,meter_wh,reason,uid,received_at,log_id,report_key) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			id, ts(stop), reported, bad, meter, in.Reason, in.UID, ts(now), in.LogID, key); err != nil {
			return err
		}
		if err := storeSamples(ctx, tx, id, in.Data, now); err != nil {
			return err
		}
		if _, err := s.rederive(ctx, tx, id); err != nil {
			return err
		}
		return s.limitEvent(ctx, tx, id, now, earlier(stop, now))
	})
}

// orphan creates the session for a stop whose transaction we do not know. It returns 0 for a stop of a previous backend.
func (s *Store) orphan(ctx context.Context, tx *sql.Tx, in StopIn, key string, stop time.Time, bad bool, now time.Time) (int64, error) {
	var added string
	if err := tx.QueryRowContext(ctx, `SELECT created_at FROM charge_points WHERE id=?`, in.CP).Scan(&added); err == nil && !bad && stop.Before(pt(added)) {
		return 0, audit(ctx, tx, now, "charge_point", in.CP, "stop from a previous backend ignored",
			map[string]any{"transaction_id": in.TxID, "meter_stop_wh": in.MeterStop, "stopped_at": ts(stop), "reason": in.Reason, "log_id": in.LogID})
	}
	start := stop
	for _, d := range in.Data {
		if d.HasTS && plausible(d.TS, now) && d.TS.Before(start) {
			start = d.TS.UTC().Truncate(time.Second)
		}
	}
	id, err := newID(ctx, tx, now)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sessions(id,cp_id,connector_id,uid,start_at,start_bad,orphan_key,received_at,start_log_id,started_at,changed_at) VALUES(?,?,0,?,?,?,?,?,?,?,?)`,
		id, in.CP, in.UID, ts(start), bad, key, ts(now), in.LogID, ts(start), ts(now))
	return id, err
}

type MeterIn struct {
	CP        string
	Connector int
	TxID      int64
	HasTx     bool
	Samples   []Sample
}

type MeterOut struct {
	SessionID  int64
	RemoteStop bool // the person's monthly limit or the session's stop-after energy is reached: ask the charger to stop (again)
	LimitHit   bool // ... for the first time: the card list needs the new status
	Unmatched  bool // a transaction id we do not know: nothing was attached
}

// liveWindow is how fresh a reading without a transaction id must be to show up in the live display.
const liveWindow = 5 * time.Minute

// clockSkew is how far before its assignment a card may have been used and still belong to the new owner.
const clockSkew = 5 * time.Minute

// AddMeterValues appends the readings of a transaction to its session. Readings without a transaction id are no facts:
// they only feed the live display of the one running session on exactly that connector. Unknown ids change nothing.
func (s *Store) AddMeterValues(ctx context.Context, in MeterIn) (MeterOut, error) {
	var out MeterOut
	err := s.tx(ctx, func(tx *sql.Tx) error {
		now := s.Now()
		if !in.HasTx {
			return s.live(ctx, tx, in, now)
		}
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM sessions WHERE id=? AND cp_id=? AND orphan_key=''`, in.TxID, in.CP).Scan(&id)
		if err == sql.ErrNoRows {
			out.Unmatched = true
			return nil
		}
		if err != nil {
			return err
		}
		if err := storeSamples(ctx, tx, id, in.Samples, now); err != nil {
			return err
		}
		if _, err := s.rederive(ctx, tx, id); err != nil {
			return err
		}
		out.SessionID = id
		// monthly limit or the energy of "stop after" reached while charging: ask for a stop, again every 2 minutes until the charger accepts
		var person, lim, stopAfter sql.NullInt64
		var sent int
		var lastTry sql.NullString
		var state, began string
		var energy int64
		if err := tx.QueryRowContext(ctx, `SELECT s.person_id,p.monthly_limit_wh,s.limit_stop_sent,s.limit_stop_at,s.state,s.started_at,s.energy_wh,sc.stop_after_wh FROM sessions s
			LEFT JOIN people p ON p.id=s.person_id LEFT JOIN session_current sc ON sc.session_id=s.id WHERE s.id=?`, id).
			Scan(&person, &lim, &sent, &lastTry, &state, &began, &energy, &stopAfter); err != nil {
			return err
		}
		if sent < 2 && state == "active" && (!lastTry.Valid || !pt(lastTry.String).After(now.Add(-2*time.Minute))) {
			month := false
			if person.Valid && lim.Valid {
				e, err := s.monthEnergy(ctx, tx, person.Int64, pt(began)) // the month of the session, as in the event
				if err != nil {
					return err
				}
				month = e >= lim.Int64
			}
			if month || stopAfter.Valid && energy >= stopAfter.Int64 {
				if _, err := tx.ExecContext(ctx, `UPDATE sessions SET limit_stop_sent=1,limit_stop_at=? WHERE id=?`, ts(now), id); err != nil {
					return err
				}
				out.RemoteStop, out.LimitHit = true, month && sent == 0
			}
		}
		return s.limitEvent(ctx, tx, id, now, newest(in.Samples, now))
	})
	return out, err
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// newest is the time of the latest reading, at most now.
func newest(l []Sample, now time.Time) time.Time {
	at := time.Time{}
	for _, m := range l {
		if t, bad := normTS(m.TS, m.HasTS, now); !bad && t.After(at) {
			at = t
		}
	}
	if at.IsZero() {
		return now
	}
	return earlier(at, now)
}

// limitEvent announces a person's monthly limit once per month, whichever message pushed the total over it (readings, the
// final stop, an offline replay). The month is the one of the session; at is the time of the reading that crossed it.
func (s *Store) limitEvent(ctx context.Context, tx *sql.Tx, id int64, now, at time.Time) error {
	var person, lim sql.NullInt64
	var start string
	if err := tx.QueryRowContext(ctx, `SELECT s.person_id,p.monthly_limit_wh,s.started_at FROM sessions s LEFT JOIN people p ON p.id=s.person_id WHERE s.id=?`, id).Scan(&person, &lim, &start); err != nil {
		return err
	}
	if !person.Valid || !lim.Valid {
		return nil
	}
	t := pt(start)
	e, err := s.monthEnergy(ctx, tx, person.Int64, t)
	if err != nil || e < lim.Int64 {
		return err
	}
	first, err := announceOnce(ctx, tx, fmt.Sprintf("limit:%d:%s", person.Int64, t.In(s.Loc).Format("2006-01")), now)
	if err != nil || !first {
		return err
	}
	return s.sessionEvent(ctx, tx, "limit.reached", id, at, "")
}

func (s *Store) live(ctx context.Context, tx *sql.Tx, in MeterIn, now time.Time) error {
	if in.Connector < 1 {
		return nil
	}
	open, err := ids(ctx, tx, `SELECT id FROM sessions WHERE cp_id=? AND connector_id=? AND orphan_key='' AND state='active'`, in.CP, in.Connector)
	if err != nil || len(open) != 1 {
		return err
	}
	var best *Sample
	var bestAt time.Time
	for i, m := range in.Samples {
		if t, bad := normTS(m.TS, m.HasTS, now); !bad && (m.EnergyWh != nil || m.PowerW != nil) && t.After(now.Add(-liveWindow)) && !t.After(now.Add(liveWindow)) && (best == nil || t.After(bestAt)) {
			best, bestAt = &in.Samples[i], t
		}
	}
	if best == nil || best.EnergyWh == nil && best.PowerW == nil || best.EnergyWh != nil && *best.EnergyWh < 0 || best.PowerW != nil && *best.PowerW < 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO live(cp_id,connector_id,session_id,wh,w,at) VALUES(?,?,?,?,?,?) ON CONFLICT(cp_id,connector_id) DO UPDATE SET session_id=excluded.session_id,wh=excluded.wh,w=excluded.w,at=excluded.at
		WHERE excluded.at>=live.at OR live.session_id<>excluded.session_id`, in.CP, in.Connector, open[0], best.EnergyWh, best.PowerW, ts(bestAt))
	return err
}

// LimitStopAccepted records that the charger accepted the stop request for a session that hit its monthly limit.
func (s *Store) LimitStopAccepted(ctx context.Context, id int64) error {
	_, err := s.w.ExecContext(ctx, `UPDATE sessions SET limit_stop_sent=2 WHERE id=?`, id)
	return err
}

// offlineLimit is how long a charger may be silent before its open sessions count as lost.
const offlineLimit = 7 * 24 * time.Hour

// SweepLostStops marks sessions whose charger went Available (or rebooted without resuming) 10 minutes ago without a
// stop, or went silent for 7 days, as lost, and announces finished sessions whose end has been stable for 2 minutes.
func (s *Store) SweepLostStops(ctx context.Context) (int, error) {
	n := 0
	err := s.tx(ctx, func(tx *sql.Tx) error {
		cut := ts(s.Now().Add(-10 * time.Minute))
		long := ts(s.Now().Add(-time.Hour))
		list, err := ids(ctx, tx, `SELECT s.id FROM sessions s
			LEFT JOIN connectors c ON c.cp_id=s.cp_id AND c.connector_id=s.connector_id
			JOIN charge_points cp ON cp.id=s.cp_id
			WHERE s.state='active' AND (
			  (c.status='Available' AND c.since>s.started_at AND c.since<=? AND (COALESCE(cp.connected_at,'')<=? OR c.since<=?))
			  OR (c.status='Available' AND c.since<=s.started_at AND c.ts>s.started_at AND c.ts>=COALESCE(s.last_meter_at,s.started_at) AND s.received_at<=? AND (COALESCE(cp.connected_at,'')<=? OR c.since<=?))
			  OR (cp.booted_at>s.started_at AND cp.booted_at<=? AND COALESCE(s.last_meter_at,s.started_at)<cp.booted_at
			      AND COALESCE(c.status,'') NOT IN ('Charging','SuspendedEV','SuspendedEVSE'))
			  OR cp.last_seen_at<?)`, cut, cut, long, cut, cut, long, cut, ts(s.Now().Add(-offlineLimit)))
		if err != nil {
			return err
		}
		for _, id := range list {
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET lost_at=? WHERE id=?`, ts(s.Now()), id); err != nil {
				return err
			}
			if _, err := s.rederive(ctx, tx, id); err != nil {
				return err
			}
			n++
		}
		if err := s.announceFinished(ctx, tx); err != nil {
			return err
		}
		return s.announceReminders(ctx, tx)
	})
	return n, err
}

// LastSession returns the newest session of a connector.
func (s *Store) LastSession(ctx context.Context, cp string, connector int) (Session, error) {
	var id int64
	if err := s.r.QueryRowContext(ctx, `SELECT id FROM sessions WHERE cp_id=? AND connector_id=? AND ignored=0 ORDER BY started_at DESC,id DESC LIMIT 1`, cp, connector).Scan(&id); err != nil {
		return Session{}, notFound(err)
	}
	return s.GetSession(ctx, id)
}

// RunningSession returns the open session of a connector, if any, as it is shown live: a fresher reading without a
// transaction id replaces the power and may raise the energy on screen, nothing else.
func (s *Store) RunningSession(ctx context.Context, cp string, connector int) (Session, bool) {
	var id int64
	err := s.r.QueryRowContext(ctx, `SELECT id FROM sessions WHERE cp_id=? AND connector_id=? AND state='active' ORDER BY started_at DESC LIMIT 1`, cp, connector).Scan(&id)
	if err != nil {
		return Session{}, false
	}
	x, err := s.GetSession(ctx, id)
	if err != nil {
		return x, false
	}
	var sid int64
	var wh, w sql.NullInt64
	var at string
	if err := s.r.QueryRowContext(ctx, `SELECT session_id,wh,w,at FROM live WHERE cp_id=? AND connector_id=?`, cp, connector).Scan(&sid, &wh, &w, &at); err == nil && sid == id &&
		s.Now().Sub(pt(at)) <= liveWindow && (x.LastMeterAt == nil || pt(at).After(*x.LastMeterAt)) {
		if w.Valid {
			x.PowerW = &w.Int64
		}
		if wh.Valid && x.MeterStartWh != nil && wh.Int64-*x.MeterStartWh > x.EnergyWh {
			x.EnergyWh = wh.Int64 - *x.MeterStartWh
		}
	}
	_ = s.fillLive(ctx, s.r, &x)
	return x, true
}
