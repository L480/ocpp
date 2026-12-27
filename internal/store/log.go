package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type LogEntry struct {
	ID        int64     `json:"id"`
	TS        time.Time `json:"ts"`
	CP        string    `json:"charge_point"`
	Dir       string    `json:"dir"`
	Action    string    `json:"action"`
	MessageID string    `json:"message_id"`
	Payload   string    `json:"payload"`
}

// LogFrame stores a raw frame and returns its id (0 when the write failed; logging never blocks OCPP).
func (s *Store) LogFrame(ctx context.Context, cp, dir, action, msgID, payload string) int64 {
	var buf bytes.Buffer
	if json.Compact(&buf, []byte(payload)) == nil {
		payload = buf.String() // the charger sends pretty-printed JSON
	}
	keep := 0
	if action == "StartTransaction" || action == "StopTransaction" {
		keep = 1
	}
	r, err := s.w.ExecContext(ctx, `INSERT INTO ocpp_log(ts,cp_id,dir,action,message_id,payload,keep) VALUES(?,?,?,?,?,?,?)`,
		ts(s.Now()), cp, dir, action, msgID, payload, keep)
	if err != nil {
		return 0
	}
	id, _ := r.LastInsertId()
	return id
}

// KeepFrame keeps a frame for the full retention instead of the shorter one for readings.
func (s *Store) KeepFrame(ctx context.Context, id int64) {
	_, _ = s.w.ExecContext(ctx, `UPDATE ocpp_log SET keep=2 WHERE id=? AND keep=0`, id)
}

// PruneLog deletes frames older than days, except start/stop transactions.
func (s *Store) PruneLog(ctx context.Context, days int) (int64, error) {
	// meter readings of sessions are in meter_values anyway, their frames only stay a week
	m, err := s.w.ExecContext(ctx, `DELETE FROM ocpp_log WHERE keep=0 AND action='MeterValues' AND ts<?`, ts(s.Now().AddDate(0, 0, -7)))
	if err != nil {
		return 0, err
	}
	n1, _ := m.RowsAffected()
	r, err := s.w.ExecContext(ctx, `DELETE FROM ocpp_log WHERE keep<>1 AND ts<?`, ts(s.Now().AddDate(0, 0, -days)))
	if err != nil {
		return 0, err
	}
	n2, err := r.RowsAffected()
	return n1 + n2, err
}

func (s *Store) Log(ctx context.Context, cp, action string, limit int) ([]LogEntry, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT id,ts,cp_id,dir,action,message_id,payload FROM ocpp_log WHERE cp_id=?`
	args := []any{cp}
	if action != "" {
		q += ` AND action=?`
		args = append(args, action)
	}
	return scanLog(s.r.QueryContext(ctx, q+` ORDER BY id DESC LIMIT ?`, append(args, limit)...))
}

func scanLog(rows *sql.Rows, err error) ([]LogEntry, error) {
	return collect(func(r scanner) (e LogEntry, err error) {
		var t string
		err = r.Scan(&e.ID, &t, &e.CP, &e.Dir, &e.Action, &e.MessageID, &e.Payload)
		e.TS = pt(t)
		return
	})(rows, err)
}
