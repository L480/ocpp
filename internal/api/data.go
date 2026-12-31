package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

func qBool(v string) (*bool, error) {
	switch strings.ToLower(v) {
	case "":
		return nil, nil
	case "true", "1", "yes":
		t := true
		return &t, nil
	case "false", "0", "no":
		f := false
		return &f, nil
	}
	return nil, store.Bad("Invalid boolean: %s", v)
}

func qInt(v string, def int) (int, error) {
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, store.Bad("Invalid number: %s", v)
	}
	return n, nil
}

// sessionFilter parses the shared filter; "to" is inclusive (a date means the end of that local day).
func (s *Server) sessionFilter(r *http.Request) (store.SessionFilter, error) {
	q := r.URL.Query()
	var f store.SessionFilter
	var err error
	if v := q.Get("person"); v == "none" {
		f.Person = -1 // sessions without a person
	} else if v != "" {
		if f.Person, err = strconv.ParseInt(v, 10, 64); err != nil || f.Person <= 0 {
			return f, store.Bad("Invalid person")
		}
	}
	// card_uid and card_id are exact; card takes a UID first and an id if no card has that UID
	if v := q.Get("card_uid"); v != "" {
		f.UID = store.NormUID(v)
	}
	if v := q.Get("card_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return f, store.Bad("Invalid card_id")
		}
		c, err := s.St.GetCard(r.Context(), id)
		if err != nil {
			return f, err
		}
		f.UID = c.UID
	}
	if v := q.Get("card"); v != "" {
		c, err := s.St.ResolveCard(r.Context(), v)
		if err != nil {
			return f, err
		}
		f.UID = c.UID
	}
	f.CP = q.Get("charge_point")
	if v := q.Get("from"); v != "" {
		t, err := store.ParseWhen(v, s.St.Loc, false)
		if err != nil {
			return f, err
		}
		f.From = &t
	}
	if v := q.Get("to"); v != "" {
		t, err := store.ParseWhen(v, s.St.Loc, true)
		if err != nil {
			return f, err
		}
		t = t.Add(time.Second)
		f.To = &t
	}
	if f.State = q.Get("state"); f.State != "" && f.State != "active" && f.State != "completed" && f.State != "estimated" && f.State != "ignored" {
		return f, store.Bad("Invalid state")
	}
	if f.Billed, err = qBool(q.Get("billed")); err != nil {
		return f, err
	}
	if f.Review, err = qBool(q.Get("review")); err != nil {
		return f, err
	}
	if f.Limit, err = qInt(q.Get("limit"), 100); err != nil {
		return f, err
	}
	f.Offset, err = qInt(q.Get("offset"), 0)
	return f, err
}

func (s *Server) sessions(r *http.Request) (any, error) {
	f, err := s.sessionFilter(r)
	if err != nil {
		return nil, err
	}
	l, err := s.St.Sessions(r.Context(), f)
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": l.Items, "totals": l.Totals, "limit": max(1, min(f.Limit, 1000)), "offset": f.Offset}, nil
}

func (s *Server) session(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return s.detail(r.Context(), id)
}

func (s *Server) patchSession(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var p store.SessionPatch
	if err := decode(r, &p); err != nil {
		return nil, err
	}
	if err := s.St.UpdateSession(r.Context(), id, p); err != nil {
		return nil, err
	}
	return s.detail(r.Context(), id)
}

// ignoreSession and restoreSession take the version the operator saw.
func (s *Server) ignoreSession(r *http.Request) (any, error) {
	return s.versioned(r, s.St.IgnoreSession)
}
func (s *Server) restoreSession(r *http.Request) (any, error) {
	return s.versioned(r, s.St.RestoreSession)
}

func (s *Server) useReported(r *http.Request) (any, error) {
	return s.versioned(r, s.St.UseReported)
}

func (s *Server) versioned(r *http.Request, do func(context.Context, int64, string) error) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b struct {
		Version string `json:"version"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if err := do(r.Context(), id, b.Version); err != nil {
		return nil, err
	}
	return s.detail(r.Context(), id)
}

func (s *Server) people(r *http.Request) (any, error) {
	return s.St.ListPeople(r.Context(), r.URL.Query().Get("archived") == "1")
}

func (s *Server) person(r *http.Request, id int64) (store.Person, error) {
	l, err := s.St.ListPeople(r.Context(), true)
	if err != nil {
		return store.Person{}, err
	}
	for _, p := range l {
		if p.ID == id {
			return p, nil
		}
	}
	return store.Person{}, store.ErrNotFound
}

func (s *Server) createPerson(r *http.Request) (any, error) {
	var b store.PersonIn
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	id, err := s.St.CreatePerson(r.Context(), b)
	if err != nil {
		return nil, err
	}
	p, err := s.person(r, id)
	return created{p}, err
}

func (s *Server) patchPerson(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b store.PersonPatch
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if err := s.St.UpdatePerson(r.Context(), id, b); err != nil {
		return nil, err
	}
	blocked := b.Active != nil && !*b.Active || b.Archived != nil && *b.Archived
	s.WB.NotifyCardsChanged(blocked)
	return s.person(r, id)
}

func (s *Server) deletePerson(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	if err := s.St.DeletePerson(r.Context(), id); err != nil {
		return nil, err
	}
	s.WB.NotifyCardsChanged(true)
	return map[string]bool{"ok": true}, nil
}

func (s *Server) cards(r *http.Request) (any, error) {
	return s.St.ListCards(r.Context(), r.URL.Query().Get("archived") == "1")
}

func (s *Server) createCard(r *http.Request) (any, error) {
	var b struct {
		UID        string  `json:"uid"`
		Label      string  `json:"label"`
		Kind       string  `json:"kind"`
		PersonID   int64   `json:"person_id"`
		ValidUntil *string `json:"valid_until"`
		Earlier    bool    `json:"assign_earlier"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if b.Kind == "" {
		b.Kind = "rfid"
	}
	var vu *time.Time
	if b.ValidUntil != nil && *b.ValidUntil != "" {
		t, err := store.ParseUntil(*b.ValidUntil, s.St.Loc)
		if err != nil {
			return nil, err
		}
		vu = &t
	}
	id, err := s.St.CreateCard(r.Context(), b.UID, b.Label, b.Kind, b.PersonID, vu, earlierFrom(b.Earlier))
	if err != nil {
		return nil, err
	}
	c, err := s.St.GetCard(r.Context(), id)
	return created{c}, err
}

func (s *Server) createDigital(r *http.Request) (any, error) {
	var b struct {
		PersonID int64  `json:"person_id"`
		Label    string `json:"label"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	c, err := s.St.CreateDigital(r.Context(), b.PersonID, b.Label)
	if err != nil {
		return nil, err
	}
	return created{c}, nil
}

func (s *Server) patchCard(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b store.CardPatch
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	if err := s.St.UpdateCard(r.Context(), id, b); err != nil {
		return nil, err
	}
	blocked := b.Status != nil && *b.Status == "blocked" || b.Archived != nil && *b.Archived
	s.WB.NotifyCardsChanged(blocked)
	return s.St.GetCard(r.Context(), id)
}

func (s *Server) rejectedTags(r *http.Request) (any, error) { return s.St.RejectedTags(r.Context()) }

func (s *Server) dismissTag(r *http.Request) (any, error) {
	return map[string]bool{"ok": true}, s.St.DismissRejected(r.Context(), r.PathValue("uid"))
}

func (s *Server) prices(r *http.Request) (any, error) {
	q := r.URL.Query()
	ref, err := qInt(q.Get("ref"), 0)
	if err != nil {
		return nil, err
	}
	return s.St.ListPrices(r.Context(), q.Get("scope"), int64(ref))
}

func (s *Server) createPrice(r *http.Request) (any, error) {
	var b struct {
		Scope     string `json:"scope"`
		RefID     int64  `json:"ref_id"`
		PriceE4   *int64 `json:"price_e4"`
		ValidFrom string `json:"valid_from"`
		Label     string `json:"label"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	from := s.St.Now()
	if b.ValidFrom != "" {
		t, err := store.ParseWhen(b.ValidFrom, s.St.Loc, false)
		if err != nil {
			return nil, err
		}
		from = t
	}
	if dry, _ := qBool(r.URL.Query().Get("dry_run")); dry != nil && *dry {
		return s.St.PreviewPrice(r.Context(), b.Scope, b.RefID, b.PriceE4, from)
	}
	if _, err := s.St.AddPrice(r.Context(), b.Scope, b.RefID, b.PriceE4, from, b.Label); err != nil {
		return nil, err
	}
	l, err := s.St.ListPrices(r.Context(), b.Scope, b.RefID)
	return created{l}, err
}

func (s *Server) patchPrice(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b store.PricePatch
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, s.St.UpdatePrice(r.Context(), id, b)
}

func (s *Server) deletePrice(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, s.St.DeletePrice(r.Context(), id)
}

func (s *Server) statements(r *http.Request) (any, error) {
	p, err := qInt(r.URL.Query().Get("person"), 0)
	if err != nil {
		return nil, err
	}
	return s.St.ListStatements(r.Context(), int64(p))
}

type stmtReq struct {
	PersonID int64  `json:"person_id"`
	EndDate  string `json:"end_date"`
	Hash     string `json:"hash"` // of the preview the user confirmed
}

func (s *Server) previewStatement(r *http.Request) (any, error) {
	var b stmtReq
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	return s.St.PreviewStatement(r.Context(), b.PersonID, b.EndDate)
}

func (s *Server) createStatement(r *http.Request) (any, error) {
	var b stmtReq
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	st, err := s.St.CreateStatement(r.Context(), b.PersonID, b.EndDate, b.Hash)
	return created{st}, err
}

func (s *Server) statement(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	st, err := s.St.GetStatement(r.Context(), id)
	if err != nil {
		return nil, err
	}
	out := struct {
		store.Statement
		Payment *payInfo `json:"payment,omitempty"` // present when the page shows a payment code
	}{Statement: st}
	if n, err := s.svc(); err == nil {
		if p := n.PayBlock(r.Context(), st); p != nil {
			out.Payment = &payInfo{p.Holder, p.IBAN, p.Reference, p.Amount}
		}
	}
	return out, nil
}

type payInfo struct {
	Holder    string `json:"holder"`
	IBAN      string `json:"iban"`
	Reference string `json:"reference"`
	Amount    string `json:"amount"`
}

func (s *Server) statementPaid(paid bool) handler {
	return func(r *http.Request) (any, error) {
		id, err := pathID(r)
		if err != nil {
			return nil, err
		}
		if err := s.St.SetPaid(r.Context(), id, paid); err != nil {
			return nil, err
		}
		return s.St.GetStatement(r.Context(), id)
	}
}

func (s *Server) cancelStatement(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	if err := s.St.CancelStatement(r.Context(), id); err != nil {
		return nil, err
	}
	return s.St.GetStatement(r.Context(), id)
}

func (s *Server) changes(r *http.Request) (any, error) {
	q := r.URL.Query()
	n, err := qInt(q.Get("limit"), 200)
	if err != nil {
		return nil, err
	}
	return s.St.Changes(r.Context(), q.Get("entity"), q.Get("entity_id"), n)
}

func (s *Server) unknownCPs(r *http.Request) (any, error) { return s.St.UnknownCPs(r.Context()) }

func (s *Server) dismissCP(r *http.Request) (any, error) {
	return map[string]bool{"ok": true}, s.St.DismissUnknownCP(r.Context(), r.PathValue("id"))
}

func earlierFrom(earlier bool) (t time.Time) {
	if earlier {
		return store.Earlier
	}
	return
}

func (s *Server) currency(r *http.Request) (any, error) {
	return map[string]any{"code": s.St.Currency(r.Context()).Code, "currencies": store.Currencies}, nil
}

func (s *Server) putCurrency(r *http.Request) (any, error) {
	var b struct {
		Code string `json:"code"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	return s.St.SetCurrency(r.Context(), b.Code)
}

// detail is a session with what the charger has of its current.
func (s *Server) detail(ctx context.Context, id int64) (any, error) {
	d, err := s.St.SessionDetail(ctx, id)
	if err != nil {
		return nil, err
	}
	s.stamp(&d.Session)
	return d, nil
}

// stamp adds to the current of a running session what the charger has of it.
func (s *Server) stamp(x *store.Session) {
	if x.Current != nil && x.Current.Limit != nil {
		x.Current.State = s.WB.CurrentState(x.CP, x.ID)
		x.Current.Reported = s.WB.CurrentReported(x.CP, x.ID)
	}
}
