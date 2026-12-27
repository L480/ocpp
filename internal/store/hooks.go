package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	HookStarted        = "started"
	HookAlreadyStarted = "already_started"
	HookBusy           = "busy"
	HookNotPluggedIn   = "not_plugged_in"
	HookCardRefused    = "card_refused"
	HookRejected       = "rejected"
	HookOffline        = "offline"
	HookError          = "error" // internal failure, HTTP 500
)

var HookResults = []string{HookStarted, HookAlreadyStarted, HookBusy, HookNotPluggedIn, HookCardRefused, HookRejected, HookOffline, HookError}

type StartHook struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CP         string     `json:"charge_point"`
	Connector  int        `json:"connector"`
	CardID     int64      `json:"card_id"`
	CardLabel  string     `json:"card_label"`
	CardUID    string     `json:"card_uid"`
	PersonName string     `json:"person_name"`
	Enabled    bool       `json:"enabled"`
	Broken     string     `json:"broken"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	LastResult string     `json:"last_result"`
}

type HookIn struct {
	Name      string `json:"name"`
	CP        string `json:"charge_point"`
	Connector int    `json:"connector"`
	CardID    int64  `json:"card_id"`
}

type HookPatch struct {
	Name      *string `json:"name"`
	Connector *int    `json:"connector"`
	CardID    *int64  `json:"card_id"`
	Enabled   *bool   `json:"enabled"`
}

const hookCols = `h.id,h.name,h.cp_id,h.connector_id,h.card_id,c.label,c.uid,p.name,h.enabled,c.archived_at IS NOT NULL,p.archived_at IS NOT NULL,h.created_at,h.last_used_at,h.last_result`
const hookFrom = ` FROM start_hooks h JOIN cards c ON c.id=h.card_id JOIN people p ON p.id=c.person_id`

func scanHook(r scanner) (h StartHook, err error) {
	var ca, pa bool
	var cr string
	var lu sql.NullString
	err = r.Scan(&h.ID, &h.Name, &h.CP, &h.Connector, &h.CardID, &h.CardLabel, &h.CardUID, &h.PersonName, &h.Enabled, &ca, &pa, &cr, &lu, &h.LastResult)
	h.CreatedAt, h.LastUsedAt = pt(cr), ptp(lu)
	switch {
	case ca:
		h.Broken = "card archived"
	case pa:
		h.Broken = "person archived"
	}
	return
}

func (s *Store) ListHooks(ctx context.Context) ([]StartHook, error) {
	return collect(scanHook)(s.r.QueryContext(ctx, `SELECT `+hookCols+hookFrom+` ORDER BY h.name,h.id`))
}

func (s *Store) GetHook(ctx context.Context, id int64) (StartHook, error) {
	return getHook(ctx, s.r, id)
}

func getHook(ctx context.Context, q dbq, id int64) (StartHook, error) {
	h, err := scanHook(q.QueryRowContext(ctx, `SELECT `+hookCols+hookFrom+` WHERE h.id=?`, id))
	return h, notFound(err)
}

func hookName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if l := utf8.RuneCountInString(n); l < 1 || l > 60 {
		return "", Bad("Name must be 1 to 60 characters")
	}
	return n, nil
}

func hookConnector(c int) (int, error) {
	if c < 0 {
		return 0, Bad("Invalid connector")
	}
	if c == 0 {
		c = 1
	}
	return c, nil
}

func hookCard(ctx context.Context, q dbq, id int64) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM cards c JOIN people p ON p.id=c.person_id WHERE c.id=? AND c.archived_at IS NULL AND p.archived_at IS NULL`, id).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return Bad("Unknown card")
	}
	return nil
}

func newToken() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	t := base64.RawURLEncoding.EncodeToString(b)
	h := sha256.Sum256([]byte(t))
	return t, h[:], nil
}

func hookErr(err error) error {
	if isUnique(err) {
		return Conflict("A start hook with this name already exists")
	}
	return err
}

func (s *Store) CreateHook(ctx context.Context, in HookIn) (StartHook, string, error) {
	name, err := hookName(in.Name)
	if err != nil {
		return StartHook{}, "", err
	}
	conn, err := hookConnector(in.Connector)
	if err != nil {
		return StartHook{}, "", err
	}
	tok, hash, err := newToken()
	if err != nil {
		return StartHook{}, "", err
	}
	var h StartHook
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM charge_points WHERE id=?`, in.CP).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return Bad("Unknown charger")
		}
		if err := hookCard(ctx, tx, in.CardID); err != nil {
			return err
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO start_hooks(name,cp_id,connector_id,card_id,token_hash,created_at) VALUES(?,?,?,?,?,?)`, name, in.CP, conn, in.CardID, hash, ts(s.Now()))
		if err != nil {
			return err
		}
		id, _ := r.LastInsertId()
		if h, err = getHook(ctx, tx, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "start_hook", id, "create", map[string]any{"name": name, "charge_point": in.CP, "connector": conn, "card_id": in.CardID})
	})
	if err != nil {
		return StartHook{}, "", hookErr(err)
	}
	return h, tok, nil
}

func (s *Store) UpdateHook(ctx context.Context, id int64, p HookPatch) (StartHook, error) {
	var h StartHook
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := getHook(ctx, tx, id); err != nil {
			return err
		}
		d, r := map[string]any{}, &run{ctx: ctx, tx: tx}
		if p.Name != nil {
			n, err := hookName(*p.Name)
			if err != nil {
				return err
			}
			r.x(`UPDATE start_hooks SET name=? WHERE id=?`, n, id)
			d["name"] = n
		}
		if p.Connector != nil {
			c, err := hookConnector(*p.Connector)
			if err != nil {
				return err
			}
			r.x(`UPDATE start_hooks SET connector_id=? WHERE id=?`, c, id)
			d["connector"] = c
		}
		if p.CardID != nil {
			if err := hookCard(ctx, tx, *p.CardID); err != nil {
				return err
			}
			r.x(`UPDATE start_hooks SET card_id=? WHERE id=?`, *p.CardID, id)
			d["card_id"] = *p.CardID
		}
		if p.Enabled != nil {
			r.x(`UPDATE start_hooks SET enabled=? WHERE id=?`, *p.Enabled, id)
			d["enabled"] = *p.Enabled
		}
		if r.err != nil {
			return r.err
		}
		var err error
		if h, err = getHook(ctx, tx, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "start_hook", id, "update", d)
	})
	return h, hookErr(err)
}

func (s *Store) RotateHook(ctx context.Context, id int64) (StartHook, string, error) {
	tok, hash, err := newToken()
	if err != nil {
		return StartHook{}, "", err
	}
	var h StartHook
	err = s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE start_hooks SET token_hash=? WHERE id=?`, hash, id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if h, err = getHook(ctx, tx, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "start_hook", id, "update", map[string]string{"token": "rotated"})
	})
	if err != nil {
		return StartHook{}, "", err
	}
	return h, tok, nil
}

func (s *Store) DeleteHook(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		h, err := getHook(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM start_hooks WHERE id=?`, id); err != nil {
			return err
		}
		return audit(ctx, tx, s.Now(), "start_hook", id, "delete", map[string]string{"name": h.Name})
	})
}

// CheckHookToken is false for an unknown id, a wrong token and a disabled hook alike.
func (s *Store) CheckHookToken(ctx context.Context, id int64, token string) (StartHook, bool, error) {
	var stored []byte
	err := s.r.QueryRowContext(ctx, `SELECT token_hash FROM start_hooks WHERE id=?`, id).Scan(&stored)
	if err == sql.ErrNoRows {
		stored, err = make([]byte, sha256.Size), nil
	}
	if err != nil {
		return StartHook{}, false, err
	}
	sum := sha256.Sum256([]byte(token))
	match := subtle.ConstantTimeCompare(sum[:], stored) == 1
	if !match {
		return StartHook{}, false, nil
	}
	h, err := s.GetHook(ctx, id)
	if err == ErrNotFound {
		return StartHook{}, false, nil
	}
	if err != nil || !h.Enabled {
		return StartHook{}, false, err
	}
	return h, true, nil
}

func (s *Store) RecordHookCall(ctx context.Context, h StartHook, result string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE start_hooks SET last_used_at=?,last_result=? WHERE id=?`, ts(s.Now()), result, h.ID); err != nil {
			return err
		}
		if err := audit(ctx, tx, s.Now(), "start_hook", h.ID, "call", map[string]string{"result": result}); err != nil {
			return err
		}
		return bump(ctx, tx, "hook:"+result)
	})
}

func (s *Store) HookCalls(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	rows, err := collect(func(r scanner) (x [2]any, err error) {
		var k string
		var n int64
		err = r.Scan(&k, &n)
		return [2]any{k, n}, err
	})(s.r.QueryContext(ctx, `SELECT key,n FROM delivery_stats WHERE key LIKE 'hook:%'`))
	for _, x := range rows {
		out[strings.TrimPrefix(x[0].(string), "hook:")] = x[1].(int64)
	}
	return out, err
}
