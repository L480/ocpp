package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// linkFiles is everything the public page consists of; nothing else of the UI is served under /charge/.
var linkFiles = []string{"charge.js", "panel.js", "lib.js", "icons.js", "format.mjs", "guard.mjs", "style.css", "logo.svg",
	"fonts/fira-sans-400.woff2", "fonts/fira-sans-500.woff2", "fonts/fira-sans-600.woff2", "fonts/fira-code.woff2"}

// linkHandler serves the page behind a charging link and its calls, nothing else: a proxy opens /charge/ to the internet.
// The only input besides the token is a small strict body that can choose a current up to the card's maximum, switch the
// schedule off or set an energy to stop after, never pause; the token stays in the fragment of the address, so no log or referrer sees it.
func (s *Server) linkHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /charge/status", s.withLink(s.linkStatus))
	mux.HandleFunc("POST /charge/start", s.withLink(s.linkCommand("start", false, s.WB.StartByLink)))
	mux.HandleFunc("POST /charge/stop", s.withLink(s.linkCommand("stop", false, func(ctx context.Context, cp string, c store.Card, ch store.CurrentChange) (string, error) {
		if !ch.Empty() {
			return "", store.Bad("A stop takes no input")
		}
		return s.WB.StopByLink(ctx, cp, c)
	})))
	mux.HandleFunc("POST /charge/current", s.withLink(s.linkCommand("current", true, func(ctx context.Context, cp string, c store.Card, ch store.CurrentChange) (string, error) {
		if ch.StopAfter.Set {
			return "", store.Bad("A current change takes no stop_after_wh")
		}
		return s.WB.ChangeByLink(ctx, cp, c, ch)
	})))
	mux.HandleFunc("POST /charge/stop-after", s.withLink(s.linkCommand("stop-after", true, s.WB.StopAfterByLink)))
	if s.Static != nil {
		file := func(path, name string) {
			mux.HandleFunc("GET /charge/"+path, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-cache")
				http.ServeFileFS(w, r, s.Static, name)
			})
		}
		file("{$}", "charge.html")
		for _, f := range linkFiles {
			file(f, f)
		}
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"result": "not_found"})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range map[string]string{
			"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
			"X-Robots-Tag": "noindex, nofollow, noarchive", "Cross-Origin-Opener-Policy": "same-origin", "Cross-Origin-Resource-Policy": "same-origin",
			"Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		} {
			w.Header().Set(k, v)
		}
		mux.ServeHTTP(w, r)
	})
}

type linkFunc func(w http.ResponseWriter, r *http.Request, c store.Card)

// withLink answers an unknown, replaced and removed link alike.
func (s *Server) withLink(f linkFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := s.St.LinkCard(r.Context(), bearer(r))
		if err == store.ErrNotFound {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"result": "unauthorized"})
			return
		}
		if err != nil {
			s.linkError(w, r, err)
			return
		}
		f(w, r, c)
	}
}

func (s *Server) linkError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() == nil {
		log.Printf("api: charging link: %v", err)
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"result": store.HookError})
}

type linkSession struct {
	EnergyWh    int64  `json:"energy_wh"`
	PowerW      *int64 `json:"power_w"`
	DurationS   int64  `json:"duration_s"`
	AmountCents *int64 `json:"amount_cents"`            // null without a price
	StopAfterWh *int64 `json:"stop_after_wh,omitempty"` // only while a stop-after is set
}

type linkPrice struct {
	E4      int64 `json:"price_e4"`
	Dynamic bool  `json:"dynamic"` // the current rate, it can change
}

type linkView struct {
	Charger  string         `json:"charger"`
	Person   string         `json:"person"` // whose card it is, empty while busy
	Card     string         `json:"card"`
	Online   bool           `json:"online"`
	Busy     bool           `json:"busy"` // a session of another card; nothing more is told about it
	Status   string         `json:"status"`
	Since    *time.Time     `json:"since"`
	Refused  string         `json:"refused"` // why the card cannot start now
	Currency store.Currency `json:"currency"`
	TZ       string         `json:"tz"`     // the zone of the schedule
	WaitS    int            `json:"wait_s"` // how long the charger waits for a car after a start
	Session  *linkSession   `json:"session"`
	Ended    *linkSession   `json:"ended"` // the charge of this card that is over while its car is still on the cable
	// what the running charge has, or what a start would get now; absent while busy or without Smart Charging
	Current *store.Current `json:"current,omitempty"`
	// what the whole charge costs if it stops at each amount of the stop-after list
	StopAfterCosts *store.StopCosts `json:"stop_after_costs,omitempty"`
	Price          *linkPrice       `json:"price,omitempty"` // of a kWh now; only without a running charge
}

// stillPlugged tells whether the car of an ended charge is still on the cable: Finishing means just that, and some chargers
// go on to another status right after the stop. Available and any later change mean that it is gone.
func stillPlugged(status string, since, stopped *time.Time) bool {
	return status == "Finishing" || status != "" && status != "Available" && since != nil && stopped != nil && since.Before(stopped.Add(15*time.Second))
}

func (s *Server) linkStatus(w http.ResponseWriter, r *http.Request, c store.Card) {
	ctx := r.Context()
	cp, err := s.St.GetCP(ctx, c.Link.CP)
	if err != nil {
		s.linkError(w, r, err)
		return
	}
	v := linkView{Charger: cp.Name, Card: c.Label, Online: s.WB.Online(cp.ID), Currency: s.St.Currency(ctx), TZ: s.St.Loc.String(), WaitS: 60}
	for _, k := range cp.Config {
		if n, err := strconv.Atoi(k.Value); err == nil && k.Key == "ConnectionTimeOut" {
			v.WaitS = min(max(n, 10), 300)
		}
	}
	x, running := s.St.RunningSession(ctx, cp.ID, 1)
	if running && !c.Runs(x) {
		v.Busy = true
		writeJSON(w, http.StatusOK, v)
		return
	}
	v.Person = c.PersonName
	for _, k := range cp.Connectors {
		if k.ID == 1 {
			v.Status, v.Since = k.Status, k.Since
		}
	}
	smart := s.WB.SmartCharging(cp.ID, cp.Config)
	pickedA := pickedCurrent(r, smart)
	if running {
		v.Session = &linkSession{x.EnergyWh, x.PowerW, x.DurationS, x.AmountCents, x.StopAfterWh}
		if smart {
			s.stamp(&x)
			v.Current = x.Current
		}
		if j, err := s.St.CurrentJob(ctx, x.ID); err == nil {
			v.StopAfterCosts, _ = s.St.RunningCosts(ctx, x, applyPicked(reaches(j.Rule, smart), pickedA))
		}
	} else {
		if smart {
			rule, err := s.St.RuleFor(ctx, cp.ID, c.UID)
			if err != nil {
				s.linkError(w, r, err)
				return
			}
			cur := rule.View(s.St.Now(), s.St.Loc)
			v.Current = &cur
		}
		if rule, err := s.St.RuleFor(ctx, cp.ID, c.UID); err == nil {
			if sc, err := s.St.StartCosts(ctx, c, applyPicked(reaches(rule, smart), pickedA)); err == nil && len(sc.Items) > 0 {
				v.StopAfterCosts = &sc
			}
		}
		e4, dynamic, err := s.St.PriceNow(ctx, c)
		if err != nil {
			s.linkError(w, r, err)
			return
		}
		if e4 != nil {
			v.Price = &linkPrice{*e4, dynamic}
		}
		l, err := s.St.LastSession(ctx, cp.ID, 1)
		if err != nil && err != store.ErrNotFound {
			s.linkError(w, r, err)
			return
		}
		if err == nil && strings.EqualFold(l.UID, c.UID) && l.PersonID != nil && *l.PersonID == c.PersonID && stillPlugged(v.Status, v.Since, l.StoppedAt) {
			v.Ended = &linkSession{EnergyWh: l.EnergyWh, DurationS: l.DurationS, AmountCents: l.AmountCents}
		}
		a, err := s.St.CheckCard(ctx, c.UID)
		if err != nil {
			s.linkError(w, r, err)
			return
		}
		v.Refused = a.Reason
	}
	writeJSON(w, http.StatusOK, v)
}

// pickedCurrent is the current the page has chosen; nothing without Smart Charging or when it is not a number.
func pickedCurrent(r *http.Request, smart bool) *int64 {
	n, err := strconv.ParseInt(r.URL.Query().Get("max_current"), 10, 64)
	if err != nil || !smart {
		return nil
	}
	return &n
}

// applyPicked puts the page's choice into the rule; a value that is not allowed (a maximum was lowered meanwhile) is ignored.
func applyPicked(rule store.Rule, a *int64) store.Rule {
	if a == nil {
		return rule
	}
	if r, err := rule.Apply(store.CurrentChange{Chosen: store.Opt[int64]{Set: true, V: a}}); err == nil {
		return r
	}
	return rule
}

var linkCodes = map[string]int{
	store.HookStarted: 200, store.HookAlreadyStarted: 200, store.LinkStopped: 200,
	store.HookBusy: 409, store.HookCardRefused: 409, store.HookRejected: 409, store.LinkNotRunning: 409,
	store.LinkWait: 429, store.HookOffline: 503, store.LinkChanged: 200,
}

type linkBody struct {
	MaxCurrent     store.Opt[int64] `json:"max_current"`
	IgnoreSchedule *bool            `json:"ignore_schedule"`
	StopAfterWh    store.Opt[int64] `json:"stop_after_wh"`
}

var errInvalid = errors.New("invalid")

// readLinkBody reads the strict body of a link call: at most 1 KiB, known fields only. A link can never pause and can only switch
// the schedule off, because switching a charge on and off in turns wears out the contactor.
func readLinkBody(w http.ResponseWriter, r *http.Request) (store.CurrentChange, error) {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	var b linkBody
	if err := d.Decode(&b); err != nil {
		if errors.Is(err, io.EOF) {
			return store.CurrentChange{}, nil
		}
		return store.CurrentChange{}, errInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return store.CurrentChange{}, errInvalid
	}
	if b.MaxCurrent.Set && b.MaxCurrent.V != nil && *b.MaxCurrent.V == 0 || b.IgnoreSchedule != nil && !*b.IgnoreSchedule {
		return store.CurrentChange{}, errInvalid
	}
	return store.CurrentChange{Chosen: b.MaxCurrent, IgnoreSchedule: b.IgnoreSchedule, StopAfter: b.StopAfterWh}, nil
}

func (s *Server) linkCommand(action string, needsBody bool, send func(context.Context, string, store.Card, store.CurrentChange) (string, error)) linkFunc {
	return func(w http.ResponseWriter, r *http.Request, c store.Card) {
		ctx := store.WithActor(r.Context(), "charging link")
		ch, err := readLinkBody(w, r)
		if err == nil && needsBody && ch.Empty() {
			err = errInvalid
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"result": "invalid"})
			return
		}
		res, err := send(ctx, c.Link.CP, c, ch)
		var se *store.Err
		if errors.As(err, &se) && se.Code == http.StatusBadRequest {
			writeJSON(w, http.StatusBadRequest, map[string]string{"result": "invalid"})
			return
		}
		if err != nil {
			s.linkError(w, r, err)
			return
		}
		if res == store.HookStarted || res == store.LinkStopped || res == store.LinkChanged || res == store.HookRejected {
			if err := s.St.RecordLinkCall(context.WithoutCancel(ctx), c.ID, action, res); err != nil {
				log.Printf("api: charging link: recording the call failed: %v", err)
			}
		}
		code, known := linkCodes[res]
		if !known {
			code = http.StatusInternalServerError
		}
		writeJSON(w, code, map[string]string{"result": res})
	}
}

func (s *Server) createLink(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b struct {
		CP string `json:"charge_point"`
	}
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	l, tok, err := s.St.SetLink(r.Context(), id, b.CP)
	if err != nil {
		return nil, err
	}
	return created{struct {
		store.CardLink
		Token string `json:"token"`
	}{l, tok}}, nil
}

func (s *Server) deleteLink(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, s.St.DeleteLink(r.Context(), id)
}
