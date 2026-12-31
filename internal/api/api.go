// Package api serves the JSON REST API, the metrics endpoint and the embedded UI.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/L480/plugkeeper/internal/notify"
	"github.com/L480/plugkeeper/internal/ocpp"
	"github.com/L480/plugkeeper/internal/store"
	"github.com/L480/plugkeeper/internal/update"
)

// Wallbox is what the API needs from the OCPP server.
type Wallbox interface {
	Online(id string) bool
	RemoteStart(ctx context.Context, cp string, connector int, uid string, ch store.CurrentChange) error
	SetCurrent(ctx context.Context, cp string, sessionID int64, ch store.CurrentChange) (store.Current, error)
	CurrentState(cp string, sessionID int64) string
	CurrentReported(cp string, sessionID int64) *int64
	DefaultState(cp string, cfg []store.ConfigKey, max *int64) string
	CheckLimit(ctx context.Context, cp string, connector int) (*int64, error)
	SmartCharging(cp string, cfg []store.ConfigKey) bool
	RemoteStop(ctx context.Context, cp string, sessionID int64) error
	Unlock(ctx context.Context, cp string, connector int) error
	Reset(ctx context.Context, cp, kind string) error
	ChangeAvailability(ctx context.Context, cp string, connector int, kind string) (string, error)
	ClearCache(ctx context.Context, cp string) error
	Trigger(ctx context.Context, cp, message string, connector int) error
	GetConfig(ctx context.Context, cp string) ([]store.ConfigKey, error)
	ChangeConfig(ctx context.Context, cp, key, value string) (string, error)
	ApplyRecommended(ctx context.Context, cp string) ([]ocpp.KeyResult, error)
	SyncList(ctx context.Context, cp string) (string, error)
	NotifyCardsChanged(blocked bool)
	StartByHook(ctx context.Context, cp string, connector int, cardID int64) (string, error)
	StartByLink(ctx context.Context, cp string, card store.Card, ch store.CurrentChange) (string, error)
	ChangeByLink(ctx context.Context, cp string, card store.Card, ch store.CurrentChange) (string, error)
	StopByLink(ctx context.Context, cp string, card store.Card) (string, error)
	StopAfterByLink(ctx context.Context, cp string, card store.Card, ch store.CurrentChange) (string, error)
}

type Server struct {
	St           *store.Store
	WB           Wallbox
	Version      string
	Update       *update.Checker
	OCPPPort     string
	Static       fs.FS
	AllowedHosts []string // hostnames accepted besides IP literals and localhost
	Notify       *notify.Service

	hookFails hookLimit
}

type created struct{ v any }

type handler func(r *http.Request) (any, error)

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.St.Ping(r.Context()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /metrics", s.metrics)
	mux.HandleFunc("POST /hooks/start/{id}", s.hookStart)
	links := s.linkHandler()
	mux.Handle("GET /charge/", links)
	mux.Handle("POST /charge/", links)
	h := func(method, path string, f handler) { mux.HandleFunc(method+" /api/v1"+path, s.wrap(f)) }
	h("GET", "/meta", s.meta)
	h("GET", "/currency", s.currency)
	h("PUT", "/currency", s.putCurrency)
	h("GET", "/overview", s.overview)
	h("GET", "/sessions", s.sessions)
	h("GET", "/sessions/{id}", s.session)
	h("PATCH", "/sessions/{id}", s.patchSession)
	h("POST", "/sessions/{id}/ignore", s.ignoreSession)
	h("POST", "/sessions/{id}/restore", s.restoreSession)
	h("POST", "/sessions/{id}/use-reported", s.useReported)
	h("GET", "/people", s.people)
	h("POST", "/people", s.createPerson)
	h("PATCH", "/people/{id}", s.patchPerson)
	h("DELETE", "/people/{id}", s.deletePerson)
	h("GET", "/cards", s.cards)
	h("POST", "/cards", s.createCard)
	h("POST", "/cards/digital", s.createDigital)
	h("PATCH", "/cards/{id}", s.patchCard)
	h("POST", "/cards/{id}/link", s.createLink)
	h("DELETE", "/cards/{id}/link", s.deleteLink)
	h("GET", "/rejected-tags", s.rejectedTags)
	h("DELETE", "/rejected-tags/{uid}", s.dismissTag)
	h("GET", "/prices", s.prices)
	h("POST", "/prices", s.createPrice)
	h("PATCH", "/prices/{id}", s.patchPrice)
	h("DELETE", "/prices/{id}", s.deletePrice)
	h("GET", "/tariff", s.tariff)
	h("PUT", "/tariff", s.putTariff)
	h("DELETE", "/tariff", s.deleteTariff)
	h("GET", "/statements", s.statements)
	h("POST", "/statements", s.createStatement)
	h("POST", "/statements/preview", s.previewStatement)
	h("GET", "/statements/{id}", s.statement)
	mux.HandleFunc("GET /api/v1/statements/{id}/pdf", s.statementPDF)
	mux.HandleFunc("GET /api/v1/statements/{id}/payment-qr", s.statementQR)
	h("GET", "/payment", s.payment)
	h("PUT", "/payment", s.putPayment)
	h("POST", "/statements/{id}/paid", s.statementPaid(true))
	h("POST", "/statements/{id}/unpaid", s.statementPaid(false))
	h("POST", "/statements/{id}/cancel", s.cancelStatement)
	h("GET", "/charge-points", s.chargePoints)
	h("POST", "/charge-points", s.createCP)
	h("GET", "/charge-points/{id}", s.chargePoint)
	h("PATCH", "/charge-points/{id}", s.patchCP)
	h("DELETE", "/charge-points/{id}", s.deleteCP)
	h("GET", "/charge-points/{id}/config", s.config)
	h("PUT", "/charge-points/{id}/config", s.putConfig)
	h("GET", "/charge-points/{id}/log", s.cpLog)
	h("GET", "/charge-points/{id}/costs", s.costs)
	for _, c := range []string{"start", "stop", "unlock", "reset", "availability", "clear-cache", "sync-list", "trigger", "apply-recommended", "current", "stop-after", "check-limit"} {
		h("POST", "/charge-points/{id}/"+c, s.command(c))
	}
	h("GET", "/unknown-charge-points", s.unknownCPs)
	h("DELETE", "/unknown-charge-points/{id}", s.dismissCP)
	h("GET", "/start-hooks", s.hooks)
	h("POST", "/start-hooks", s.createHook)
	h("PATCH", "/start-hooks/{id}", s.patchHook)
	h("DELETE", "/start-hooks/{id}", s.deleteHook)
	h("POST", "/start-hooks/{id}/rotate", s.rotateHook)
	h("GET", "/changes", s.changes)
	s.notifyRoutes(h, mux)
	var files http.Handler
	if s.Static != nil {
		files = http.FileServerFS(s.Static)
	}
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if files == nil || strings.HasPrefix(r.URL.Path, "/api/") {
			writeErr(w, store.ErrNotFound)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-origin request rejected"})
	}))
	return s.guard(cop.Handler(mux))
}

func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Referrer-Policy", "same-origin")
		hd.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		if !s.hostAllowed(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Unknown host " + r.Host + " (ALLOWED_HOSTS)"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if a := r.Header.Get("Cf-Access-Authenticated-User-Email"); a != "" {
			r = r.WithContext(store.WithActor(r.Context(), a))
		}
		next.ServeHTTP(w, r)
	})
}

// hostAllowed blocks DNS rebinding: a rebound name arrives with its own Host header.
func (s *Server) hostAllowed(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" || net.ParseIP(host) != nil || !strings.Contains(host, ".") { // a name without a dot is a container or LAN short name, not a rebound public one
		return true
	}
	for _, a := range s.AllowedHosts {
		if strings.EqualFold(a, host) {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	var se *store.Err
	var ce *ocpp.CallError
	var mb *http.MaxBytesError
	switch {
	case errors.As(err, &se):
		writeJSON(w, se.Code, map[string]string{"error": se.Msg})
	case errors.As(err, &ce):
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": ce.Error()})
	case errors.As(err, &mb):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Request too large"})
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "Timeout"})
	default:
		log.Printf("api: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal error"})
	}
}

func (s *Server) wrap(f handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := f(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		if c, ok := v.(created); ok {
			writeJSON(w, http.StatusCreated, c.v)
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

// decode reads a strict JSON body; an empty body decodes to the zero value.
func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			return err
		}
		return store.Bad("Invalid request: %v", err)
	}
	if d.More() {
		return store.Bad("Invalid request: trailing data")
	}
	return nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, store.ErrNotFound
	}
	return id, nil
}

func (s *Server) meta(r *http.Request) (any, error) {
	var upd any
	if v, url := s.Update.Available(); v != "" {
		upd = map[string]string{"version": v, "url": url}
	}
	return map[string]any{"version": s.Version, "tz": s.St.Loc.String(), "ocpp_port": s.OCPPPort, "currency": s.St.Currency(r.Context()), "update": upd}, nil
}
