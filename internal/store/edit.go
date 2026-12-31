package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type SessionPatch struct {
	Version      string     `json:"version"` // from the session detail: the facts, corrections and owner this edit was made on
	PersonID     Opt[int64] `json:"person_id"`
	Note         *string    `json:"note"`
	MeterStartWh Opt[int64] `json:"meter_start_wh"`
	MeterStopWh  Opt[int64] `json:"meter_stop_wh"`
	StartedAt    *string    `json:"started_at"`
	StoppedAt    *string    `json:"stopped_at"`
	Reviewed     *bool      `json:"reviewed"` // confirm the values as they are
}

const changedMsg = "The session has changed, please check it again"

// open loads the session inside the write transaction and refuses an edit made on another version than the current one.
func (s *Store) open(ctx context.Context, tx *sql.Tx, id int64, version string) (Derived, cached, error) {
	s.byOperator = true
	f, c, err := s.loadFacts(ctx, tx, id)
	if err != nil {
		return Derived{}, c, notFound(err)
	}
	d := derive(f)
	v, err := s.version(ctx, tx, id, d)
	if err != nil {
		return d, c, err
	}
	switch {
	case version == "":
		return d, c, Bad("The version of the session is missing")
	case version != v:
		return d, c, Conflict(changedMsg)
	case c.stmt.Valid:
		return d, c, Conflict("Billed sessions are read-only")
	}
	return d, c, nil
}

// version is what an edit must send back: the derived values and the corrections plus the price the screen shows,
// because the price decides what the operator is confirming.
func (s *Store) version(ctx context.Context, q dbq, id int64, d Derived) (string, error) {
	x, err := s.getSession(ctx, q, id)
	if err != nil {
		return "", err
	}
	var e4 int64 = -1
	// the average of a running session moves with every reading, which must not fail an edit of its note
	if x.PriceE4 != nil && !(x.State == "active" && x.PriceSource == "tariff") {
		e4 = *x.PriceE4
	}
	return hashOf(d.Ver, fmt.Sprintf("%d|%s", e4, x.PriceSource)), nil
}

// UpdateSession writes the operator's corrections next to the facts; the facts stay as the charger sent them.
// A running session only takes person and note. Only explicit confirmation closes an open review for
// exactly these facts: anything that arrives later reopens it. Only complete, ordered values can be confirmed.
func (s *Store) UpdateSession(ctx context.Context, id int64, p SessionPatch) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		cur, _, err := s.open(ctx, tx, id, p.Version)
		if err != nil {
			return err
		}
		fields := p.MeterStartWh.Set || p.MeterStopWh.Set || p.StartedAt != nil || p.StoppedAt != nil
		confirm := fields && cur.Review == "" || p.Reviewed != nil && *p.Reviewed
		switch {
		case cur.Ignored:
			return Conflict("Restore the session first")
		case (fields || confirm) && cur.State == "active":
			return Conflict("A running session can only change person and note")
		case p.MeterStartWh.Set && p.MeterStartWh.V != nil && *p.MeterStartWh.V < 0, p.MeterStopWh.Set && p.MeterStopWh.V != nil && *p.MeterStopWh.V < 0:
			return Bad("A meter reading cannot be negative")
		}
		r := &run{ctx: ctx, tx: tx}
		r.x(`INSERT OR IGNORE INTO corrections(session_id) VALUES(?)`, id)
		set := func(col string, v any) { r.x(`UPDATE corrections SET `+col+`=? WHERE session_id=?`, v, id) }
		if p.PersonID.Set {
			if p.PersonID.V != nil {
				var n int
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM people WHERE id=?`, *p.PersonID.V).Scan(&n); err != nil || n == 0 {
					return Bad("Unknown person")
				}
			}
			set("set_person", true)
			set("person_id", p.PersonID.arg())
		}
		if p.Note != nil {
			set("note", *p.Note)
		}
		if p.MeterStartWh.Set {
			set("meter_start", p.MeterStartWh.arg())
		}
		if p.MeterStopWh.Set {
			set("meter_stop", p.MeterStopWh.arg())
		}
		for col, v := range map[string]*string{"start_at": p.StartedAt, "end_at": p.StoppedAt} {
			if v == nil {
				continue
			}
			var arg any
			if *v != "" {
				t, err := ParseWhen(*v, s.Loc, false)
				if err != nil {
					return err
				}
				arg = ts(t)
			}
			set(col, arg)
		}
		if fields && !confirm {
			// A correction can remove the last reason without approving the result.
			set("reviewed_fp", "pending")
		}
		if r.err != nil {
			return r.err
		}
		d, err := s.rederive(ctx, tx, id)
		if err != nil {
			return err
		}
		if confirm {
			if err := complete(d); err != nil {
				return err
			}
			if fields && d.Energy > ImplausibleWh {
				set("reviewed_fp", "pending")
			} else {
				set("reviewed_fp", d.FP)
			}
			if r.err != nil {
				return r.err
			}
			if _, err := s.derive1(ctx, tx, id); err != nil {
				return err
			}
		}
		return audit(ctx, tx, s.Now(), "session", id, "update", map[string]any{"patch": p, "review_before": cur.Review})
	})
}

// complete is what a confirmation needs: both readings and the end present, in order, and not above the next session.
func complete(d Derived) error {
	var missing []string
	if d.MeterStart == nil {
		missing = append(missing, "the start reading")
	}
	if d.MeterStop == nil {
		missing = append(missing, "the end reading")
	}
	if d.End == nil {
		missing = append(missing, "the end time")
	}
	switch {
	case len(missing) > 0:
		return Bad("Cannot mark it as reviewed, %s missing", strings.Join(missing, " and "))
	case *d.MeterStop < *d.MeterStart:
		return Bad("The end reading is lower than the start reading")
	case d.End.Before(d.Start):
		return Bad("The end is before the start")
	case d.Overlap:
		return Bad("Cannot mark it as reviewed, it %s", d.OverlapNote)
	}
	return nil
}

// IgnoreSession takes a finished session out of the books ("not ours"); RestoreSession takes it back. Billed sessions are read-only.
func (s *Store) IgnoreSession(ctx context.Context, id int64, version string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		cur, _, err := s.open(ctx, tx, id, version)
		if err != nil {
			return err
		}
		if cur.State == "active" || cur.Ignored {
			return Conflict("Only a finished session can be ignored")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO corrections(session_id,ignored) VALUES(?,1) ON CONFLICT(session_id) DO UPDATE SET ignored=1`, id); err != nil {
			return err
		}
		if _, err := s.rederive(ctx, tx, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "session", id, "ignore", map[string]any{"review": cur.Review})
	})
}

func (s *Store) RestoreSession(ctx context.Context, id int64, version string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		cur, _, err := s.open(ctx, tx, id, version)
		if err != nil {
			return err
		}
		if !cur.Ignored {
			return Conflict("The session is not ignored")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE corrections SET ignored=0 WHERE session_id=?`, id); err != nil {
			return err
		}
		if _, err := s.rederive(ctx, tx, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "session", id, "restore", nil)
	})
}

// UseReported drops the operator's value corrections (times and readings, not person and note) so the session shows what
// the charger reported. It confirms nothing: the review stays as the values make it.
func (s *Store) UseReported(ctx context.Context, id int64, version string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		cur, _, err := s.open(ctx, tx, id, version)
		if err != nil {
			return err
		}
		if cur.Ignored {
			return Conflict("Restore the session first")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE corrections SET start_at=NULL,end_at=NULL,meter_start=NULL,meter_stop=NULL,reviewed_fp='' WHERE session_id=?`, id); err != nil {
			return err
		}
		if _, err := s.rederive(ctx, tx, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "session", id, "use reported values", map[string]any{"review_before": cur.Review})
	})
}
