// Package store is the only code that touches SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const tf = "2006-01-02T15:04:05Z"

// idEpoch keeps session ids unique even after restoring an older backup.
var idEpoch = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

type Store struct {
	w, r *sql.DB
	Loc  *time.Location
	Now  func() time.Time
	// OnList runs after a commit that changed what the charger's local authorization list should contain
	OnList func()
	// Connected tells whether a charger is connected now; nil counts every charger as connected
	Connected func(cp string) bool

	touched    map[int64]*touch // sessions derived in the running write transaction (single writer)
	byOperator bool             // that transaction is an operator's edit: they are looking at what it changes

	mu        sync.Mutex
	listSig   string
	listSeen  bool
	touchedAt map[string]time.Time
}

// Err carries an HTTP status and a message for the user.
type Err struct {
	Code int
	Msg  string
}

func (e *Err) Error() string { return e.Msg }

func Bad(f string, a ...any) error      { return &Err{400, fmt.Sprintf(f, a...)} }
func Conflict(f string, a ...any) error { return &Err{409, fmt.Sprintf(f, a...)} }

var ErrNotFound = &Err{404, "Not found"}

type dbq interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func dsn(path string, ro bool) string {
	v := url.Values{}
	for _, p := range []string{"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)", "synchronous(FULL)", "temp_store(MEMORY)"} {
		v.Add("_pragma", p)
	}
	if ro {
		v.Add("_pragma", "query_only(1)")
	}
	return "file:" + path + "?" + v.Encode()
}

// Open opens or creates plugkeeper.db in dir; it refuses a corrupt database.
func Open(dir string, loc *time.Location) (*Store, error) {
	path := filepath.Join(dir, "plugkeeper.db")
	w, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	var qc string
	if err := w.QueryRow("PRAGMA quick_check").Scan(&qc); err != nil || qc != "ok" {
		w.Close()
		return nil, fmt.Errorf("database check failed: %v %s", err, qc)
	}
	if err := createSchema(w); err != nil {
		w.Close()
		return nil, err
	}
	r, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(4)
	return &Store{w: w, r: r, Loc: loc, Now: time.Now}, nil
}

func (s *Store) Close() error {
	_, _ = s.w.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	e1 := s.r.Close()
	if e2 := s.w.Close(); e2 != nil {
		return e2
	}
	return e1
}

// tx runs fn in one write transaction.
func (s *Store) tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// a cancelled request must not release the only write connection while fn still runs
	tx, err := s.w.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return err
	}
	s.touched, s.byOperator = map[int64]*touch{}, false
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := s.flushEvents(ctx, tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.CheckList()
	return nil
}

// CheckList fires OnList when the content of the local list differs from the last one seen.
func (s *Store) CheckList() {
	if s.OnList == nil {
		return
	}
	e, err := s.LocalList(context.Background())
	if err != nil {
		return
	}
	var b strings.Builder
	for _, x := range e {
		fmt.Fprintf(&b, "%s:%s:%s:%v|", x.UID, x.Status, x.Parent, x.Expiry)
	}
	s.mu.Lock()
	changed := s.listSeen && s.listSig != b.String()
	s.listSig, s.listSeen = b.String(), true
	s.mu.Unlock()
	if changed {
		s.OnList()
	}
}

func ts(t time.Time) string { return t.UTC().Format(tf) }

func pt(s string) time.Time {
	t, _ := time.Parse(tf, s)
	return t
}

func ptp(s sql.NullString) *time.Time {
	if !s.Valid || s.String == "" {
		return nil
	}
	t := pt(s.String)
	return &t
}

func nts(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ts(*t)
}

type actorKey struct{}

func WithActor(ctx context.Context, a string) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

func audit(ctx context.Context, q dbq, now time.Time, entity string, id any, action string, detail any) error {
	a, _ := ctx.Value(actorKey{}).(string)
	d, _ := json.Marshal(detail)
	_, err := q.ExecContext(ctx, `INSERT INTO changes(ts,actor,entity,entity_id,action,detail) VALUES(?,?,?,?,?,?)`,
		ts(now), a, entity, fmt.Sprint(id), action, string(d))
	return err
}

// Audit records a change that does not go through a store method (commands).
func (s *Store) Audit(ctx context.Context, entity string, id any, action string, detail any) error {
	return audit(ctx, s.w, s.Now(), entity, id, action, detail)
}

// Opt distinguishes "absent" from "null" in PATCH bodies.
type Opt[T any] struct {
	Set bool
	V   *T
}

func (o *Opt[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.V = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.V = &v
	return nil
}

func (o Opt[T]) MarshalJSON() ([]byte, error) { return json.Marshal(o.V) }

func (o Opt[T]) arg() any {
	if o.V == nil {
		return nil
	}
	return *o.V
}

type Change struct {
	ID       int64           `json:"id"`
	TS       time.Time       `json:"ts"`
	Actor    string          `json:"actor"`
	Entity   string          `json:"entity"`
	EntityID string          `json:"entity_id"`
	Action   string          `json:"action"`
	Detail   json.RawMessage `json:"detail"`
}

func (s *Store) Changes(ctx context.Context, entity, entityID string, limit int) ([]Change, error) {
	return s.changes(ctx, s.r, entity, entityID, limit)
}

func (s *Store) changes(ctx context.Context, q dbq, entity, entityID string, limit int) ([]Change, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	var where []string
	var args []any
	if entity != "" {
		where, args = append(where, "entity=?"), append(args, entity)
	}
	if entityID != "" {
		where, args = append(where, "entity_id=?"), append(args, entityID)
	}
	w := ""
	if len(where) > 0 {
		w = "WHERE " + strings.Join(where, " AND ")
	}
	rows, err := q.QueryContext(ctx, `SELECT id,ts,actor,entity,entity_id,action,detail FROM changes `+w+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Change{}
	for rows.Next() {
		var c Change
		var t, d string
		if err := rows.Scan(&c.ID, &t, &c.Actor, &c.Entity, &c.EntityID, &c.Action, &d); err != nil {
			return nil, err
		}
		c.TS, c.Detail = pt(t), json.RawMessage(d)
		out = append(out, c)
	}
	return out, rows.Err()
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// monthBounds returns the UTC bounds of the calendar month (in the configured zone) containing t.
func (s *Store) monthBounds(t time.Time) (time.Time, time.Time) {
	l := t.In(s.Loc)
	a := time.Date(l.Year(), l.Month(), 1, 0, 0, 0, 0, s.Loc)
	return a.UTC(), a.AddDate(0, 1, 0).UTC()
}

// run executes statements in order and keeps the first error, so update sequences need no error plumbing.
type run struct {
	ctx context.Context
	tx  *sql.Tx
	err error
}

func (r *run) x(q string, a ...any) {
	if r.err == nil {
		_, r.err = r.tx.ExecContext(r.ctx, q, a...)
	}
}

// collect turns the rows of a query into a slice: collect(scan)(db.QueryContext(...)).
type scanner = interface{ Scan(...any) error }

func collect[T any](scan func(scanner) (T, error)) func(*sql.Rows, error) ([]T, error) {
	return func(rows *sql.Rows, err error) ([]T, error) {
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []T{}
		for rows.Next() {
			v, err := scan(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, rows.Err()
	}
}
