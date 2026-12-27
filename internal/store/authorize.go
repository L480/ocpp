package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type AuthResult struct {
	Status   string // Accepted, Blocked, Expired, Invalid
	Reason   string
	PersonID *int64
	CardID   *int64
	Parent   string
	Expiry   *time.Time
}

func ParentTag(personID int64) string { return fmt.Sprintf("P%d", personID) }

func (s *Store) monthEnergy(ctx context.Context, q dbq, person int64, now time.Time) (int64, error) {
	a, b := s.monthBounds(now)
	var e int64
	err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(energy_wh),0) FROM sessions WHERE person_id=? AND started_at>=? AND started_at<?`, person, ts(a), ts(b)).Scan(&e)
	return e, err
}

func (s *Store) authorize(ctx context.Context, q dbq, uid string, now time.Time) (AuthResult, error) {
	uid = NormUID(uid)
	var cid, pid int64
	var status string
	var vu, carch, parch sql.NullString
	var active bool
	var lim sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT c.id,c.status,c.valid_until,c.archived_at,c.person_id,p.active,p.archived_at,p.monthly_limit_wh
		FROM cards c JOIN people p ON p.id=c.person_id WHERE c.uid=?`, uid).Scan(&cid, &status, &vu, &carch, &pid, &active, &parch, &lim)
	if err == sql.ErrNoRows || err == nil && (carch.Valid || parch.Valid) {
		return AuthResult{Status: "Invalid", Reason: "unknown card"}, nil
	}
	if err != nil {
		return AuthResult{}, err
	}
	r := AuthResult{Status: "Accepted", PersonID: &pid, CardID: &cid, Parent: ParentTag(pid), Expiry: ptp(vu)}
	switch {
	case status == "blocked":
		r.Status, r.Reason = "Blocked", "card blocked"
	case !active:
		r.Status, r.Reason = "Blocked", "person blocked"
	case r.Expiry != nil && !r.Expiry.After(now):
		r.Status, r.Reason = "Expired", "card expired"
	case lim.Valid:
		e, err := s.monthEnergy(ctx, q, pid, now)
		if err != nil {
			return r, err
		}
		if e >= lim.Int64 {
			r.Status, r.Reason = "Blocked", "monthly limit reached"
		}
	}
	return r, nil
}

func noteRejected(ctx context.Context, q dbq, uid, cp, reason string, now time.Time) error {
	uid = NormUID(uid)
	if uid == "" {
		return nil
	}
	_, err := q.ExecContext(ctx, `INSERT INTO rejected_tags(uid,cp_id,reason,last_seen) VALUES(?,?,?,?)
		ON CONFLICT(uid) DO UPDATE SET cp_id=excluded.cp_id,reason=excluded.reason,last_seen=excluded.last_seen,count=count+1`, uid, cp, reason, ts(now))
	if err != nil {
		return err
	}
	return emit(ctx, q, now, Event{Type: "card.rejected", ChargePoint: cp, Card: uid, Detail: map[string]any{"reason": reason}}, "card:"+cp+"|"+uid+"|"+reason, 10*time.Minute)
}

// Authorize answers an Authorize request and records non-accepted presentations.
func (s *Store) Authorize(ctx context.Context, uid, cp string) (AuthResult, error) {
	var r AuthResult
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		now := s.Now()
		if r, err = s.authorize(ctx, tx, uid, now); err != nil {
			return err
		}
		if r.Status != "Accepted" {
			return noteRejected(ctx, tx, uid, cp, r.Reason, now)
		}
		return nil
	})
	return r, err
}

// CheckCard reports whether a card may start now (used before a remote start).
func (s *Store) CheckCard(ctx context.Context, uid string) (AuthResult, error) {
	return s.authorize(ctx, s.r, uid, s.Now())
}
