package api

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

const (
	hookFailures = 10
	hookWindow   = time.Minute
	hookMaxIDs   = 1000
)

type failWindow struct {
	from time.Time
	n    int
}

// hookLimit counts failed token checks per hook id in a fixed window, in memory.
type hookLimit struct {
	mu sync.Mutex
	m  map[int64]*failWindow
}

// fail records a failure and reports whether the id is over the limit.
func (l *hookLimit) fail(id int64, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[int64]*failWindow{}
	}
	w := l.m[id]
	if w != nil && now.Sub(w.from) >= hookWindow {
		delete(l.m, id)
		w = nil
	}
	if w == nil {
		if len(l.m) >= hookMaxIDs {
			for k, v := range l.m {
				if now.Sub(v.from) >= hookWindow {
					delete(l.m, k)
				}
			}
			if len(l.m) >= hookMaxIDs {
				return true
			}
		}
		w = &failWindow{from: now}
		l.m[id] = w
	}
	w.n++
	return w.n > hookFailures
}

func bearer(r *http.Request) string {
	scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(tok)
}

var hookStatus = map[string]int{
	store.HookStarted: 200, store.HookAlreadyStarted: 200,
	store.HookBusy: 409, store.HookNotPluggedIn: 409, store.HookCardRefused: 409, store.HookRejected: 409,
	store.HookOffline: 503,
}

func (s *Server) hookStart(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 0 {
		id = 0
	}
	h, ok, err := s.St.CheckHookToken(r.Context(), id, bearer(r))
	if err != nil {
		if r.Context().Err() == nil {
			log.Printf("api: start hook %d: %v", id, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"result": store.HookError})
		}
		return
	}
	if !ok {
		if s.hookFails.fail(id, s.St.Now()) {
			w.Header().Set("Retry-After", "60")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"result": "rate_limited"})
			return
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"result": "unauthorized"})
		return
	}
	ctx := store.WithActor(r.Context(), "hook:"+h.Name)
	res, err := s.WB.StartByHook(ctx, h.CP, h.Connector, h.CardID)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		log.Printf("api: start hook %d: %v", h.ID, err)
		res = store.HookError
	}
	if err := s.St.RecordHookCall(context.WithoutCancel(ctx), h, res); err != nil {
		log.Printf("api: start hook %d: recording the call failed: %v", h.ID, err)
	}
	code, known := hookStatus[res]
	if !known {
		code = http.StatusInternalServerError
	}
	writeJSON(w, code, map[string]string{"result": res})
}

type hookWithToken struct {
	store.StartHook
	Token string `json:"token"`
}

func (s *Server) hooks(r *http.Request) (any, error) { return s.St.ListHooks(r.Context()) }

func (s *Server) createHook(r *http.Request) (any, error) {
	var b store.HookIn
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	h, tok, err := s.St.CreateHook(r.Context(), b)
	if err != nil {
		return nil, err
	}
	return created{hookWithToken{h, tok}}, nil
}

func (s *Server) patchHook(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b store.HookPatch
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	return s.St.UpdateHook(r.Context(), id, b)
}

func (s *Server) deleteHook(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	if err := s.St.DeleteHook(r.Context(), id); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) rotateHook(r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	h, tok, err := s.St.RotateHook(r.Context(), id)
	if err != nil {
		return nil, err
	}
	return hookWithToken{h, tok}, nil
}
