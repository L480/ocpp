package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/L480/plugkeeper/internal/ocpp"
	"github.com/L480/plugkeeper/internal/store"
)

type cpView struct {
	store.ChargePoint
	Online  bool           `json:"online"`
	Session *store.Session `json:"session"` // the running session, if any
	// the charger takes current limits (its feature profiles list Smart Charging)
	SmartCharging bool `json:"smart_charging"`
}

func (s *Server) cpView(ctx context.Context, c store.ChargePoint) cpView {
	v := cpView{ChargePoint: c, Online: s.WB.Online(c.ID), SmartCharging: s.WB.SmartCharging(c.ID, c.Config)}
	for _, k := range v.Connectors {
		if x, ok := s.St.RunningSession(ctx, c.ID, k.ID); ok && k.ID > 0 {
			v.Session = &x
			break
		}
	}
	if v.Session == nil {
		if x, ok := s.St.RunningSession(ctx, c.ID, 1); ok {
			v.Session = &x
		}
	}
	if v.Session != nil {
		s.stamp(v.Session)
	}
	return v
}

func (s *Server) chargePoints(r *http.Request) (any, error) {
	l, err := s.St.ListCPs(r.Context())
	if err != nil {
		return nil, err
	}
	out := make([]cpView, len(l))
	for i, c := range l {
		out[i] = s.cpView(r.Context(), c)
		out[i].Config = nil
	}
	return out, nil
}

func (s *Server) chargePoint(r *http.Request) (any, error) {
	c, err := s.St.GetCP(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	v := s.cpView(r.Context(), c)
	v.Config = nil
	return v, nil
}

func (s *Server) createCP(r *http.Request) (any, error) {
	var b struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if err := s.St.CreateCP(r.Context(), b.ID, b.Name); err != nil {
		return nil, err
	}
	c, err := s.St.GetCP(r.Context(), strings.TrimSpace(b.ID))
	if err != nil {
		return nil, err
	}
	v := s.cpView(r.Context(), c)
	v.Config = nil
	return created{v}, nil
}

func (s *Server) patchCP(r *http.Request) (any, error) {
	var b store.CPPatch
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if err := s.St.UpdateCP(r.Context(), r.PathValue("id"), b); err != nil {
		return nil, err
	}
	return s.chargePoint(r)
}

func (s *Server) deleteCP(r *http.Request) (any, error) {
	return map[string]bool{"ok": true}, s.St.DeleteCP(r.Context(), r.PathValue("id"))
}

type recView struct {
	ocpp.Rec
	Current string `json:"current"`
	Status  string `json:"status"` // ok, differs, missing
}

func (s *Server) config(r *http.Request) (any, error) {
	id := r.PathValue("id")
	if r.URL.Query().Get("refresh") == "1" {
		if _, err := s.WB.GetConfig(r.Context(), id); err != nil {
			return nil, err
		}
	}
	c, err := s.St.GetCP(r.Context(), id)
	if err != nil {
		return nil, err
	}
	have := map[string]string{}
	for _, k := range c.Config {
		have[k.Key] = k.Value
	}
	recs := make([]recView, 0, len(ocpp.Recommended))
	for _, rec := range ocpp.Recommended {
		v := recView{Rec: rec}
		cur, ok := have[rec.Key]
		switch {
		case !ok:
			v.Status = "missing"
		case ocpp.Same(rec.Key, cur, rec.Want):
			v.Status, v.Current = "ok", cur
		default:
			v.Status, v.Current = "differs", cur
		}
		recs = append(recs, v)
	}
	return map[string]any{"keys": c.Config, "fetched_at": c.ConfigAt, "recommended": recs}, nil
}

func (s *Server) putConfig(r *http.Request) (any, error) {
	var b struct{ Key, Value string }
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if b.Key == "" {
		return nil, store.Bad("Key is required")
	}
	id := r.PathValue("id")
	st, err := s.WB.ChangeConfig(r.Context(), id, b.Key, b.Value)
	if err != nil {
		return nil, err
	}
	_ = s.St.Audit(r.Context(), "charge_point", id, "config", map[string]string{"key": b.Key, "value": b.Value, "status": st})
	return map[string]string{"status": st}, nil
}

func (s *Server) cpLog(r *http.Request) (any, error) {
	q := r.URL.Query()
	n, err := qInt(q.Get("limit"), 200)
	if err != nil {
		return nil, err
	}
	return s.St.Log(r.Context(), r.PathValue("id"), q.Get("action"), n)
}

type cmdBody struct {
	Connector int    `json:"connector"`
	CardID    int64  `json:"card_id"`
	SessionID int64  `json:"session_id"`
	Type      string `json:"type"`
	Message   string `json:"message"`
	// only what was sent is recorded
	MaxCurrent     store.Opt[int64] `json:"max_current,omitzero"`
	IgnoreSchedule *bool            `json:"ignore_schedule,omitempty"`
}

func (s *Server) command(name string) handler {
	return func(r *http.Request) (any, error) {
		ctx, id := r.Context(), r.PathValue("id")
		if _, err := s.St.GetCP(ctx, id); err != nil {
			return nil, err
		}
		var b cmdBody
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		res := map[string]any{"ok": true}
		var err error
		change := store.CurrentChange{Chosen: b.MaxCurrent, IgnoreSchedule: b.IgnoreSchedule}
		switch name {
		case "start":
			var c store.Card
			if c, err = s.St.GetCard(ctx, b.CardID); err == nil {
				err = s.WB.RemoteStart(ctx, id, b.Connector, c.UID, change)
			}
		case "current":
			if change.Empty() {
				return nil, store.Bad("Send max_current or ignore_schedule")
			}
			sid := b.SessionID
			if sid == 0 {
				x, ok := s.St.RunningSession(ctx, id, max(b.Connector, 1))
				if !ok {
					return nil, store.Conflict("No session is running")
				}
				sid = x.ID
			}
			var cur store.Current
			if cur, err = s.WB.SetCurrent(ctx, id, sid, change); err == nil {
				res["current"] = cur
			}
		case "stop":
			sid := b.SessionID
			if sid == 0 {
				x, ok := s.St.RunningSession(ctx, id, max(b.Connector, 1))
				if !ok {
					return nil, store.Conflict("No session is running")
				}
				sid = x.ID
			}
			err = s.WB.RemoteStop(ctx, id, sid)
		case "unlock":
			err = s.WB.Unlock(ctx, id, b.Connector)
		case "reset":
			err = s.WB.Reset(ctx, id, b.Type)
		case "availability":
			var st string
			if st, err = s.WB.ChangeAvailability(ctx, id, b.Connector, b.Type); err == nil {
				res["status"] = st
			}
		case "clear-cache":
			err = s.WB.ClearCache(ctx, id)
		case "sync-list":
			var st string
			if st, err = s.WB.SyncList(ctx, id); err == nil {
				res["status"] = st
			}
		case "trigger":
			err = s.WB.Trigger(ctx, id, b.Message, b.Connector)
		case "apply-recommended":
			var out []ocpp.KeyResult
			if out, err = s.WB.ApplyRecommended(ctx, id); err == nil {
				res["results"] = out
			}
		}
		_ = s.St.Audit(ctx, "charge_point", id, "command:"+name, map[string]any{"request": b, "error": errText(err)})
		if err != nil {
			return nil, err
		}
		return res, nil
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
