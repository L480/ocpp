package store

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

type ConfigKey struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Readonly bool   `json:"readonly"`
}

type Connector struct {
	ID         int        `json:"id"`
	Status     string     `json:"status"`
	ErrorCode  string     `json:"error_code"`
	Info       string     `json:"info"`
	VendorCode string     `json:"vendor_error_code"`
	TS         *time.Time `json:"ts"`
	Since      *time.Time `json:"since"`
}

type ChargePoint struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	HasPassword  bool        `json:"has_password"`
	Vendor       string      `json:"vendor"`
	Model        string      `json:"model"`
	Serial       string      `json:"serial"`
	Firmware     string      `json:"firmware"`
	MeterType    string      `json:"meter_type"`
	MeterSerial  string      `json:"meter_serial"`
	BootedAt     *time.Time  `json:"booted_at"`
	LastSeenAt   *time.Time  `json:"last_seen_at"`
	RemoteAddr   string      `json:"remote_addr"`
	Config       []ConfigKey `json:"config"`
	ConfigAt     *time.Time  `json:"config_at"`
	ListVersion  int         `json:"list_version"`
	ListStatus   string      `json:"list_status"`
	CreatedAt    time.Time   `json:"created_at"`
	Connectors   []Connector `json:"connectors"`
	MaxCurrent   *int64      `json:"max_current"`
	OutOfService bool        `json:"out_of_service"`
	DefaultSent  bool        `json:"-"` // the charger may hold the TxDefaultProfile of MaxCurrent
}

var cpIDRe = regexp.MustCompile(`^[A-Za-z0-9._:@+\- ]{1,64}$`)

const cpCols = `id,name,password_hash IS NOT NULL,vendor,model,serial,firmware,meter_type,meter_serial,booted_at,last_seen_at,remote_addr,config_json,config_at,list_version,list_status,created_at,max_a,out_of_service,default_sent`

func (s *Store) loadCP(ctx context.Context, q dbq, where string, args ...any) ([]ChargePoint, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+cpCols+` FROM charge_points `+where+` ORDER BY created_at,id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChargePoint{}
	for rows.Next() {
		var c ChargePoint
		var boot, seen, cfgAt sql.NullString
		var cfg, cr string
		var mx sql.NullInt64
		if err := rows.Scan(&c.ID, &c.Name, &c.HasPassword, &c.Vendor, &c.Model, &c.Serial, &c.Firmware, &c.MeterType, &c.MeterSerial,
			&boot, &seen, &c.RemoteAddr, &cfg, &cfgAt, &c.ListVersion, &c.ListStatus, &cr, &mx, &c.OutOfService, &c.DefaultSent); err != nil {
			return nil, err
		}
		c.MaxCurrent = nullInt(mx)
		c.BootedAt, c.LastSeenAt, c.ConfigAt, c.CreatedAt = ptp(boot), ptp(seen), ptp(cfgAt), pt(cr)
		_ = json.Unmarshal([]byte(cfg), &c.Config)
		if c.Config == nil {
			c.Config = []ConfigKey{}
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		cs, err := s.connectors(ctx, q, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Connectors = cs
	}
	return out, nil
}

func (s *Store) connectors(ctx context.Context, q dbq, cp string) ([]Connector, error) {
	return collect(func(r scanner) (c Connector, err error) {
		var t, since sql.NullString
		err = r.Scan(&c.ID, &c.Status, &c.ErrorCode, &c.Info, &c.VendorCode, &t, &since)
		c.TS, c.Since = ptp(t), ptp(since)
		return
	})(q.QueryContext(ctx, `SELECT connector_id,status,error_code,info,vendor_error_code,ts,since FROM connectors WHERE cp_id=? ORDER BY connector_id`, cp))
}

func (s *Store) ListCPs(ctx context.Context) ([]ChargePoint, error) { return s.loadCP(ctx, s.r, "") }

func (s *Store) GetCP(ctx context.Context, id string) (ChargePoint, error) {
	l, err := s.loadCP(ctx, s.r, "WHERE id=?", id)
	if err != nil {
		return ChargePoint{}, err
	}
	if len(l) == 0 {
		return ChargePoint{}, ErrNotFound
	}
	return l[0], nil
}

func hashPW(pw string, salt []byte) []byte {
	h, _ := pbkdf2.Key(sha256.New, pw, salt, 100_000, 32)
	return h
}

func (s *Store) CreateCP(ctx context.Context, id, name string) error {
	id, name = strings.TrimSpace(id), strings.TrimSpace(name)
	if !cpIDRe.MatchString(id) {
		return Bad("Invalid charger ID")
	}
	if name == "" {
		name = id
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO charge_points(id,name,created_at) VALUES(?,?,?)`, id, name, ts(s.Now())); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM unknown_charge_points WHERE id=?`, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "charge_point", id, "create", map[string]string{"name": name})
	})
	if isUnique(err) {
		return Conflict("This charger already exists")
	}
	return err
}

type CPPatch struct {
	Name     *string `json:"name"`
	Password *string `json:"password"` // empty string removes the password
	// a charger's own maximum: no session gets more, null removes it
	MaxCurrent Opt[int64] `json:"max_current,omitzero"`
}

func (s *Store) UpdateCP(ctx context.Context, id string, p CPPatch) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM charge_points WHERE id=?`, id).Scan(&n); err != nil || n == 0 {
			return ErrNotFound
		}
		d, r := map[string]any{}, &run{ctx: ctx, tx: tx}
		if p.Name != nil {
			if strings.TrimSpace(*p.Name) == "" {
				return Bad("Name is required")
			}
			r.x(`UPDATE charge_points SET name=? WHERE id=?`, strings.TrimSpace(*p.Name), id)
			d["name"] = *p.Name
		}
		if p.Password != nil {
			var h, salt any
			if *p.Password != "" {
				sb := make([]byte, 16)
				_, _ = rand.Read(sb)
				h, salt = hashPW(*p.Password, sb), sb
			}
			r.x(`UPDATE charge_points SET password_hash=?,password_salt=? WHERE id=?`, h, salt, id)
			d["password"] = "changed"
		}
		if p.MaxCurrent.Set {
			if p.MaxCurrent.V != nil {
				if err := checkAmps("Maximum current", *p.MaxCurrent.V); err != nil {
					return err
				}
			}
			r.x(`UPDATE charge_points SET max_a=? WHERE id=?`, p.MaxCurrent.arg(), id)
			d["max_current"] = p.MaxCurrent.V
		}
		if r.err != nil {
			return r.err
		}
		return audit(ctx, tx, s.Now(), "charge_point", id, "update", d)
	})
}

func (s *Store) DeleteCP(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE cp_id=?`, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return Conflict("The charger has sessions and cannot be deleted")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM connectors WHERE cp_id=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM live WHERE cp_id=?`, id); err != nil {
			return err
		}
		hooks, err := collect(func(r scanner) (h [2]any, err error) { err = r.Scan(&h[0], &h[1]); return })(tx.QueryContext(ctx, `SELECT id,name FROM start_hooks WHERE cp_id=?`, id))
		if err != nil {
			return err
		}
		for _, h := range hooks {
			if _, err := tx.ExecContext(ctx, `DELETE FROM start_hooks WHERE id=?`, h[0]); err != nil {
				return err
			}
			if err := audit(ctx, tx, s.Now(), "start_hook", h[0], "delete", map[string]any{"name": h[1], "reason": "charger deleted"}); err != nil {
				return err
			}
		}
		if err := s.dropLinks(ctx, tx, `cp_id=?`, id); err != nil {
			return err
		}
		r, err := tx.ExecContext(ctx, `DELETE FROM charge_points WHERE id=?`, id)
		if err != nil {
			return err
		}
		if k, _ := r.RowsAffected(); k == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, s.Now(), "charge_point", id, "delete", nil)
	})
}

// CheckPassword returns known=false for unknown ids; ok is true when no password is set or it matches.
func (s *Store) CheckPassword(ctx context.Context, id, pw string, given bool) (known, ok bool) {
	var h, salt []byte
	err := s.r.QueryRowContext(ctx, `SELECT password_hash,password_salt FROM charge_points WHERE id=?`, id).Scan(&h, &salt)
	if err != nil {
		return false, false
	}
	if h == nil {
		return true, true
	}
	return true, given && subtle.ConstantTimeCompare(hashPW(pw, salt), h) == 1
}

// NoteUnknownCP remembers a connection attempt of an unknown id; the newest 20 are kept.
func (s *Store) NoteUnknownCP(ctx context.Context, id, addr string) error {
	if len(id) > 64 {
		id = id[:64]
	}
	if id == "" {
		return nil
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := emit(ctx, tx, s.Now(), Event{Type: "charge_point.unknown", ChargePoint: id, Detail: map[string]any{"remote_addr": addr}}, "unknown:"+id, 0); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO unknown_charge_points(id,remote_addr,last_seen) VALUES(?,?,?)
			ON CONFLICT(id) DO UPDATE SET remote_addr=excluded.remote_addr,last_seen=excluded.last_seen,count=count+1`, id, addr, ts(s.Now())); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM unknown_charge_points WHERE id NOT IN (SELECT id FROM unknown_charge_points ORDER BY last_seen DESC,rowid DESC LIMIT 20)`)
		return err
	})
}

type UnknownCP struct {
	ID         string    `json:"id"`
	RemoteAddr string    `json:"remote_addr"`
	LastSeen   time.Time `json:"last_seen"`
	Count      int       `json:"count"`
}

func (s *Store) UnknownCPs(ctx context.Context) ([]UnknownCP, error) {
	return collect(func(r scanner) (u UnknownCP, err error) {
		var t string
		err = r.Scan(&u.ID, &u.RemoteAddr, &t, &u.Count)
		u.LastSeen = pt(t)
		return
	})(s.r.QueryContext(ctx, `SELECT id,remote_addr,last_seen,count FROM unknown_charge_points ORDER BY last_seen DESC`))
}

func (s *Store) DismissUnknownCP(ctx context.Context, id string) error {
	_, err := s.w.ExecContext(ctx, `DELETE FROM unknown_charge_points WHERE id=?`, id)
	return err
}

type BootInfo struct{ Vendor, Model, Serial, Firmware, MeterType, MeterSerial string }

func (s *Store) Boot(ctx context.Context, id string, b BootInfo) error {
	_, err := s.w.ExecContext(ctx, `UPDATE charge_points SET vendor=?,model=?,serial=?,firmware=?,meter_type=?,meter_serial=?,booted_at=?,last_seen_at=? WHERE id=?`,
		b.Vendor, b.Model, b.Serial, b.Firmware, b.MeterType, b.MeterSerial, ts(s.Now()), ts(s.Now()), id)
	return err
}

func (s *Store) Seen(ctx context.Context, id, addr string) error {
	_, err := s.w.ExecContext(ctx, `UPDATE charge_points SET last_seen_at=?,connected_at=?,remote_addr=? WHERE id=?`, ts(s.Now()), ts(s.Now()), addr, id)
	return err
}

// Touch records that the charger said something: last_seen_at is written at most every 5 minutes, so a crash of this
// backend loses little. Offline for 7 days is what ends an open session (SweepLostStops).
func (s *Store) Touch(ctx context.Context, id string) {
	s.mu.Lock()
	if t, ok := s.touchedAt[id]; ok && s.Now().Sub(t) < 5*time.Minute {
		s.mu.Unlock()
		return
	}
	if s.touchedAt == nil {
		s.touchedAt = map[string]time.Time{}
	}
	s.touchedAt[id] = s.Now()
	s.mu.Unlock()
	_, _ = s.w.ExecContext(ctx, `UPDATE charge_points SET last_seen_at=? WHERE id=?`, ts(s.Now()), id)
}

// Disconnected records the end of a connection as the last time the charger was seen.
func (s *Store) Disconnected(ctx context.Context, id string) {
	s.mu.Lock()
	delete(s.touchedAt, id)
	s.mu.Unlock()
	_, _ = s.w.ExecContext(ctx, `UPDATE charge_points SET last_seen_at=? WHERE id=?`, ts(s.Now()), id)
}

type StatusIn struct {
	Connector                          int
	Status, ErrorCode, Info, VendorErr string
	TS                                 time.Time
	HasTS                              bool
}

// SetStatus stores a StatusNotification; "since" only moves when the status changes.
func (s *Store) SetStatus(ctx context.Context, cp string, in StatusIn) error {
	now := s.Now()
	t := now
	if in.HasTS && plausible(in.TS, now) {
		t = in.TS
	}
	faulty := func(status, code string) bool { return status == "Faulted" || code != "" && code != "NoError" }
	return s.tx(ctx, func(tx *sql.Tx) error {
		var pst, pcode string
		var pts, booted sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT status,error_code,ts FROM connectors WHERE cp_id=? AND connector_id=?`, cp, in.Connector).Scan(&pst, &pcode, &pts)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		// A queued older message must not overwrite a newer status, unless the charger rebooted in between or the stored time is in the future.
		if err == nil && pts.Valid && t.Before(pt(pts.String)) && !pt(pts.String).After(now) {
			if err := tx.QueryRowContext(ctx, `SELECT booted_at FROM charge_points WHERE id=?`, cp).Scan(&booted); err != nil {
				return err
			}
			if !booted.Valid || !pt(booted.String).After(pt(pts.String)) {
				return nil
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO connectors(cp_id,connector_id,status,error_code,info,vendor_error_code,ts,since) VALUES(?,?,?,?,?,?,?,?)
			ON CONFLICT(cp_id,connector_id) DO UPDATE SET
			since=CASE WHEN status=excluded.status THEN since ELSE excluded.since END,
			status=excluded.status,error_code=excluded.error_code,info=excluded.info,vendor_error_code=excluded.vendor_error_code,ts=excluded.ts`,
			cp, in.Connector, in.Status, in.ErrorCode, in.Info, in.VendorErr, ts(t), ts(now)); err != nil {
			return err
		}
		was, is := err == nil && faulty(pst, pcode), faulty(in.Status, in.ErrorCode)
		c := in.Connector
		switch {
		case is && (!was || pcode != in.ErrorCode || pst != in.Status):
			return emit(ctx, tx, now, Event{Type: "charge_point.error", OccurredAt: t, ChargePoint: cp, Connector: &c,
				Detail: map[string]any{"error_code": in.ErrorCode, "status": in.Status, "info": in.Info, "vendor_error_code": in.VendorErr}}, "", 0)
		case !is && was:
			return emit(ctx, tx, now, Event{Type: "charge_point.error_cleared", OccurredAt: t, ChargePoint: cp, Connector: &c}, "", 0)
		}
		return nil
	})
}

func (s *Store) SetConfig(ctx context.Context, cp string, keys []ConfigKey) error {
	b, _ := json.Marshal(keys)
	_, err := s.w.ExecContext(ctx, `UPDATE charge_points SET config_json=?,config_at=? WHERE id=?`, string(b), ts(s.Now()), cp)
	return err
}

// ListState is what we last pushed to the charger's local authorization list.
func (s *Store) ListState(ctx context.Context, cp string) (version int, hash, status string, err error) {
	err = s.r.QueryRowContext(ctx, `SELECT list_version,list_hash,list_status FROM charge_points WHERE id=?`, cp).Scan(&version, &hash, &status)
	return
}

func (s *Store) SetListState(ctx context.Context, cp string, version int, hash, status string) error {
	_, err := s.w.ExecContext(ctx, `UPDATE charge_points SET list_version=?,list_hash=?,list_status=? WHERE id=?`, version, hash, status, cp)
	return err
}

func (s *Store) SetListStatus(ctx context.Context, cp, status string) error {
	_, err := s.w.ExecContext(ctx, `UPDATE charge_points SET list_status=? WHERE id=?`, status, cp)
	return err
}

type ListEntry struct {
	UID    string
	Status string // Accepted or Blocked
	Parent string
	Expiry *time.Time
}

// LocalList is the content of the offline authorization list: every non-archived card. A person who reached the
// monthly limit is listed as Blocked, like an online authorization would answer.
func (s *Store) LocalList(ctx context.Context) ([]ListEntry, error) {
	type row struct {
		e   ListEntry
		pid int64
		lim sql.NullInt64
	}
	all, err := collect(func(r scanner) (x row, err error) {
		var st string
		var vu sql.NullString
		var act bool
		err = r.Scan(&x.e.UID, &st, &vu, &x.pid, &act, &x.lim)
		x.e.Status = "Accepted"
		if st == "blocked" || !act {
			x.e.Status = "Blocked"
		}
		x.e.Parent, x.e.Expiry = ParentTag(x.pid), ptp(vu)
		return
	})(s.r.QueryContext(ctx, `SELECT c.uid,c.status,c.valid_until,c.person_id,p.active,p.monthly_limit_wh FROM cards c JOIN people p ON p.id=c.person_id
		WHERE c.archived_at IS NULL AND p.archived_at IS NULL ORDER BY c.uid`))
	if err != nil {
		return nil, err
	}
	over := map[int64]bool{}
	var out []ListEntry
	for _, r := range all {
		if r.e.Status == "Accepted" && r.lim.Valid {
			o, ok := over[r.pid]
			if !ok {
				e, err := s.monthEnergy(ctx, s.r, r.pid, s.Now())
				if err != nil {
					return nil, err
				}
				o = e >= r.lim.Int64
				over[r.pid] = o
			}
			if o {
				r.e.Status = "Blocked"
			}
		}
		out = append(out, r.e)
	}
	return out, nil
}

func (s *Store) RejectedCount(ctx context.Context) int64 {
	var n int64
	_ = s.r.QueryRowContext(ctx, `SELECT COALESCE(SUM(count),0) FROM rejected_tags`).Scan(&n)
	return n
}

func (s *Store) Ping(ctx context.Context) error { return s.r.PingContext(ctx) }

// SetDefaultSent records whether the charger may hold the default profile, so removing the maximum clears it, also after a restart.
func (s *Store) SetDefaultSent(ctx context.Context, cp string, sent bool) error {
	_, err := s.w.ExecContext(ctx, `UPDATE charge_points SET default_sent=? WHERE id=?`, sent, cp)
	return err
}

// SetOutOfService records what the charger was last asked for: out of service or back in service.
func (s *Store) SetOutOfService(ctx context.Context, cp string, v bool) error {
	_, err := s.w.ExecContext(ctx, `UPDATE charge_points SET out_of_service=? WHERE id=?`, v, cp)
	return err
}
