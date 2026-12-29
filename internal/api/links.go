package api

import (
	"context"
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

// linkHandler serves the page behind a charging link and its three calls, nothing else: a proxy opens /charge/ to the internet.
// No call takes any input besides the token, and the token stays in the fragment of the address, so no log or referrer sees it.
func (s *Server) linkHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /charge/status", s.withLink(s.linkStatus))
	mux.HandleFunc("POST /charge/start", s.withLink(s.linkCommand("start", s.WB.StartByLink)))
	mux.HandleFunc("POST /charge/stop", s.withLink(s.linkCommand("stop", s.WB.StopByLink)))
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
	AmountCents *int64 `json:"amount_cents"` // null without a price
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
	WaitS    int            `json:"wait_s"` // how long the charger waits for a car after a start
	Session  *linkSession   `json:"session"`
	Ended    *linkSession   `json:"ended"` // the charge of this card that is over while its car is still on the cable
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
	v := linkView{Charger: cp.Name, Card: c.Label, Online: s.WB.Online(cp.ID), Currency: s.St.Currency(ctx), WaitS: 60}
	for _, k := range cp.Config {
		if n, err := strconv.Atoi(k.Value); err == nil && k.Key == "ConnectionTimeOut" {
			v.WaitS = min(max(n, 10), 300)
		}
	}
	x, running := s.St.RunningSession(ctx, cp.ID, 1)
	if running && !strings.EqualFold(x.UID, c.UID) {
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
	if running {
		v.Session = &linkSession{x.EnergyWh, x.PowerW, x.DurationS, x.AmountCents}
	} else {
		l, err := s.St.LastSession(ctx, cp.ID, 1)
		if err != nil && err != store.ErrNotFound {
			s.linkError(w, r, err)
			return
		}
		if err == nil && strings.EqualFold(l.UID, c.UID) && l.PersonID != nil && *l.PersonID == c.PersonID && stillPlugged(v.Status, v.Since, l.StoppedAt) {
			v.Ended = &linkSession{l.EnergyWh, nil, l.DurationS, l.AmountCents}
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

var linkCodes = map[string]int{
	store.HookStarted: 200, store.HookAlreadyStarted: 200, store.LinkStopped: 200,
	store.HookBusy: 409, store.HookCardRefused: 409, store.HookRejected: 409, store.LinkNotRunning: 409,
	store.LinkWait: 429, store.HookOffline: 503,
}

func (s *Server) linkCommand(action string, send func(context.Context, string, store.Card) (string, error)) linkFunc {
	return func(w http.ResponseWriter, r *http.Request, c store.Card) {
		ctx := store.WithActor(r.Context(), "charging link")
		res, err := send(ctx, c.Link.CP, c)
		if err != nil {
			s.linkError(w, r, err)
			return
		}
		if res == store.HookStarted || res == store.LinkStopped || res == store.HookRejected {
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
