package api

import (
	"context"
	"net/http"
	"strconv"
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
	// what the charger has of max_current: "" without one, pending, applied, rejected or not_supported
	MaxCurrentState string `json:"max_current_state"`
	// what the whole running session costs if it stops at each amount of the stop-after list
	StopAfterCosts *store.StopCosts `json:"stop_after_costs,omitempty"`
}

func (s *Server) cpView(ctx context.Context, c store.ChargePoint) cpView {
	v := cpView{ChargePoint: c, Online: s.WB.Online(c.ID), SmartCharging: s.WB.SmartCharging(c.ID, c.Config),
		MaxCurrentState: s.WB.DefaultState(c.ID, c.Config, c.MaxCurrent)}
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
		if j, err := s.St.CurrentJob(ctx, v.Session.ID); err == nil {
			v.StopAfterCosts, _ = s.St.RunningCosts(ctx, *v.Session, reaches(j.Rule, v.SmartCharging))
		}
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
	StopAfterWh    store.Opt[int64] `json:"stop_after_wh,omitzero"`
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
		change := store.CurrentChange{Chosen: b.MaxCurrent, IgnoreSchedule: b.IgnoreSchedule, StopAfter: b.StopAfterWh}
		switch name {
		case "start":
			var c store.Card
			if c, err = s.St.GetCard(ctx, b.CardID); err == nil {
				err = s.WB.RemoteStart(ctx, id, b.Connector, c.UID, change)
			}
		case "current":
			if change.StopAfter.Set {
				return nil, store.Bad("Change stop_after_wh with stop-after")
			}
			if change.Empty() {
				return nil, store.Bad("Send max_current or ignore_schedule")
			}
			var sid int64
			if sid, err = s.runningID(ctx, id, b); err != nil {
				return nil, err
			}
			var cur store.Current
			if cur, err = s.WB.SetCurrent(ctx, id, sid, change); err == nil {
				res["current"] = cur
			}
		case "stop":
			var sid int64
			if sid, err = s.runningID(ctx, id, b); err != nil {
				return nil, err
			}
			err = s.WB.RemoteStop(ctx, id, sid)
		case "stop-after":
			if !b.StopAfterWh.Set {
				return nil, store.Bad("Send stop_after_wh (null removes it)")
			}
			var sid int64
			if sid, err = s.runningID(ctx, id, b); err != nil {
				return nil, err
			}
			err = s.St.SetStopAfter(ctx, id, sid, b.StopAfterWh.V)
		case "check-limit":
			var lim *int64
			if lim, err = s.WB.CheckLimit(ctx, id, b.Connector); err == nil {
				res["limit"] = lim
			}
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

// runningID is the session of a command: the one named, else the running one of the connector.
func (s *Server) runningID(ctx context.Context, cp string, b cmdBody) (int64, error) {
	if b.SessionID != 0 {
		return b.SessionID, nil
	}
	x, ok := s.St.RunningSession(ctx, cp, max(b.Connector, 1))
	if !ok {
		return 0, store.Conflict("No session is running")
	}
	return x.ID, nil
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// costs is the price of each "stop after" amount for a start now with a card; the choices are checked like those of a start.
func (s *Server) costs(r *http.Request) (any, error) {
	ctx, q := r.Context(), r.URL.Query()
	cp, err := s.St.GetCP(ctx, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(q.Get("card_id"), 10, 64)
	if err != nil || id <= 0 {
		return nil, store.Bad("card_id is required")
	}
	card, err := s.St.GetCard(ctx, id)
	if err != nil {
		return nil, err
	}
	var ch store.CurrentChange
	if v := q.Get("max_current"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, store.Bad("Invalid max_current")
		}
		if !s.WB.SmartCharging(cp.ID, cp.Config) {
			return nil, store.Conflict("The charger does not support a current limit")
		}
		ch.Chosen = store.Opt[int64]{Set: true, V: &n}
	}
	if ch.IgnoreSchedule, err = qBool(q.Get("ignore_schedule")); err != nil {
		return nil, err
	}
	rule, err := s.St.RuleFor(ctx, cp.ID, card.UID)
	if err != nil {
		return nil, err
	}
	if rule, err = rule.Apply(ch); err != nil {
		return nil, err
	}
	return s.St.StartCosts(ctx, card, reaches(rule, s.WB.SmartCharging(cp.ID, cp.Config)))
}

// reaches is what of a rule a forecast may count on: without Smart Charging neither a limit nor a schedule gets to the charger.
func reaches(rule store.Rule, smart bool) store.Rule {
	if !smart {
		return store.Rule{}
	}
	return rule
}
