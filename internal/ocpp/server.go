// Package ocpp is a minimal OCPP 1.6J central system (WebSocket, JSON).
package ocpp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/L480/plugkeeper/internal/store"
)

type Server struct {
	St *store.Store

	PingEvery   time.Duration // default 60 s
	IdleDrop    time.Duration // default 150 s: drop only if the ping fails AND nothing arrived this long
	BootWait    time.Duration // default 15 s
	PingTimeout time.Duration // default 10 s
	CallTimeout time.Duration // default 30 s
	HookHold    time.Duration // default 60 s: a second start hook call for the same connector sends nothing
	LinkHold    time.Duration // default 30 s: no second start by a charging link
	LinkPause   time.Duration // default 3 s: no second command by a charging link

	mu      sync.Mutex
	conns   map[string]*conn
	stopped bool // set by Shutdown: a charger that connects now is turned away and tries again
	wg      sync.WaitGroup
	gates   map[connKey]*hookGate
	pending map[connKey]*pendingStart // a chosen current waiting for the StartTransaction of its card
}

func (s *Server) init() {
	if s.PingEvery == 0 {
		s.PingEvery = 60 * time.Second
	}
	if s.IdleDrop == 0 {
		s.IdleDrop = 150 * time.Second
	}
	if s.BootWait == 0 {
		s.BootWait = 15 * time.Second
	}
	if s.PingTimeout == 0 {
		s.PingTimeout = 10 * time.Second
	}
	if s.CallTimeout == 0 {
		s.CallTimeout = 30 * time.Second
	}
	if s.HookHold == 0 {
		s.HookHold = 60 * time.Second
	}
	if s.LinkHold == 0 {
		s.LinkHold = linkHold
	}
	if s.LinkPause == 0 {
		s.LinkPause = linkPause
	}
}

func (s *Server) Online(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[id] != nil
}

// Shutdown closes every connection and waits for the handlers to finish.
func (s *Server) Shutdown() {
	s.mu.Lock()
	s.stopped = true
	for _, c := range s.conns {
		c.ws.CloseNow()
		c.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func chargerID(r *http.Request) string {
	p := strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/")
	id := p[len(p)-1]
	if u, err := url.PathUnescape(id); err == nil {
		id = u
	}
	return id
}

func (s *Server) Handler() http.Handler {
	s.init()
	return http.HandlerFunc(s.serve)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "OCPP WebSocket endpoint", http.StatusUpgradeRequired)
		return
	}
	if r.Header.Get("Origin") != "" {
		http.Error(w, "browsers are not allowed here", http.StatusForbidden)
		return
	}
	id := chargerID(r)
	user, pw, given := r.BasicAuth()
	known, ok := s.St.CheckPassword(r.Context(), id, pw, given && user == id)
	if !known {
		_ = s.St.NoteUnknownCP(r.Context(), id, r.RemoteAddr)
		log.Printf("ocpp: unknown charger %q from %s", id, r.RemoteAddr)
		http.NotFound(w, r)
		return
	}
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="ocpp"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"ocpp1.6"}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	ws.SetReadLimit(1 << 20)
	if ws.Subprotocol() != "ocpp1.6" {
		log.Printf("ocpp: %s connected without the ocpp1.6 subprotocol", id)
	}
	ctx, cancel := context.WithCancel(r.Context())
	c := &conn{srv: s, id: id, ws: ws, ctx: ctx, cancel: cancel, pending: map[string]*pendingCall{}}
	c.lastRx.Store(time.Now().UnixNano())
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		cancel()
		ws.CloseNow()
		return
	}
	if s.conns == nil {
		s.conns = map[string]*conn{}
	}
	old := s.conns[id]
	s.conns[id] = c
	s.wg.Add(1) // under the lock, so that Shutdown waits for it or stops it
	s.mu.Unlock()
	if old != nil {
		old.ws.CloseNow()
		old.cancel()
	}
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		if s.conns[id] == c {
			delete(s.conns, id)
		}
		s.mu.Unlock()
		cancel()
		ws.CloseNow()
	}()
	_ = s.St.Seen(ctx, id, r.RemoteAddr)
	log.Printf("ocpp: %s connected from %s", id, r.RemoteAddr)
	go c.pinger()
	go c.bootWatch()
	c.readLoop()
	s.St.Disconnected(context.WithoutCancel(ctx), id)
	log.Printf("ocpp: %s disconnected", id)
}

type pendingCall struct {
	action string
	ch     chan callResult
}

type callResult struct {
	payload json.RawMessage
	err     error
}

// CallError is an OCPP CALLERROR sent by the charger.
type CallError struct{ Code, Desc string }

func (e *CallError) Error() string { return "The charger answered with an error: " + e.Code }

type conn struct {
	srv    *Server
	id     string
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	lastRx atomic.Int64
	booted atomic.Bool

	callMu  sync.Mutex
	pendMu  sync.Mutex
	pending map[string]*pendingCall

	postMu           sync.Mutex
	syncReq, syncRun atomic.Bool
	clearReq         atomic.Bool
	idFixLogged      atomic.Bool
	dtLogged         atomic.Bool // the periodic DataTransfer was logged on this connection
	enableTried      atomic.Bool // LocalAuthListEnabled rewritten once per connection
	cs               curState    // what this connection knows about the current limits
}

// msgID is a full UUIDv4: some firmware keeps ids in an unterminated 36 byte buffer, and a shorter id comes back
// with the tail of an earlier longer one.
func msgID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func (c *conn) send(v []any, action string) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	if err := c.ws.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	if action != "Heartbeat" && action != noLog {
		id, _ := v[1].(string)
		c.srv.St.LogFrame(context.WithoutCancel(c.ctx), c.id, "out", action, id, string(b))
	}
	return nil
}

func (c *conn) readLoop() {
	for {
		_, data, err := c.ws.Read(c.ctx)
		if err != nil {
			return
		}
		c.lastRx.Store(time.Now().UnixNano())
		c.srv.St.Touch(c.ctx, c.id)
		c.handleFrame(data)
	}
}

func (c *conn) pinger() {
	t := time.NewTicker(c.srv.PingEvery)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(c.ctx, c.srv.PingTimeout)
			err := c.ws.Ping(pctx)
			cancel()
			if err == nil {
				c.srv.St.Touch(c.ctx, c.id)
			}
			if err != nil && time.Since(time.Unix(0, c.lastRx.Load())) > c.srv.IdleDrop {
				log.Printf("ocpp: %s dropped (no ping answer, silent)", c.id)
				c.ws.CloseNow()
				c.cancel()
				return
			}
		}
	}
}

// bootWatch starts the post-connect routine for chargers that never send a BootNotification.
func (c *conn) bootWatch() {
	select {
	case <-c.ctx.Done():
	case <-time.After(c.srv.BootWait):
		if !c.booted.Load() {
			c.postConnect()
		}
	}
}

func (c *conn) handleFrame(data []byte) {
	var arr []json.RawMessage
	if err := json.Unmarshal(data, &arr); err != nil || len(arr) < 3 {
		c.srv.St.LogFrame(c.ctx, c.id, "in", "", sniffID(data), string(data))
		if id := sniffID(data); id != "" {
			_ = c.send([]any{4, id, "FormationViolation", "malformed message", struct{}{}}, "")
		}
		return
	}
	var mt fint
	_ = json.Unmarshal(arr[0], &mt)
	var id fstr
	_ = json.Unmarshal(arr[1], &id)
	switch mt {
	case 2:
		var action string
		_ = json.Unmarshal(arr[2], &action)
		payload := json.RawMessage(`{}`)
		if len(arr) > 3 {
			payload = arr[3]
		}
		var logID int64
		logged := c.worthLogging(action, payload)
		if logged {
			logID = c.srv.St.LogFrame(c.ctx, c.id, "in", action, string(id), string(data))
		}
		c.handleCall(string(id), action, payload, logID, logged)
	case 3, 4:
		c.pendMu.Lock()
		p := c.pending[string(id)]
		if p == nil && len(c.pending) == 1 {
			// a corrupted id that starts with ours (see msgID) is accepted when only one call is in flight
			for k, v := range c.pending {
				if strings.HasPrefix(string(id), k) {
					p, id = v, fstr(k)
					if c.idFixLogged.CompareAndSwap(false, true) {
						log.Printf("ocpp: %s answered with a damaged message id, accepted", c.id)
					}
				}
			}
		}
		c.pendMu.Unlock()
		action := ""
		if p != nil {
			action = p.action
		}
		c.srv.St.LogFrame(c.ctx, c.id, "in", action, string(id), string(data))
		if p == nil {
			return
		}
		res := callResult{}
		if mt == 3 {
			res.payload = arr[2]
		} else {
			e := &CallError{}
			_ = json.Unmarshal(arr[2], &e.Code)
			if len(arr) > 3 {
				_ = json.Unmarshal(arr[3], &e.Desc)
			}
			res.err = e
		}
		select {
		case p.ch <- res:
		default:
		}
	default:
		if id != "" {
			_ = c.send([]any{4, string(id), "ProtocolError", "unknown message type", struct{}{}}, "")
		}
	}
}

// noLog as the action of send keeps a frame out of the raw log.
const noLog = "\x00"

// worthLogging keeps the raw log small: idle meter readings (no transaction) and the charger's periodic vendor
// status message are chatty and carry nothing we need.
func (c *conn) worthLogging(action string, payload json.RawMessage) bool {
	switch action {
	case "Heartbeat":
		return false
	case "MeterValues":
		var r struct {
			TxID *fint `json:"transactionId"`
		}
		_ = json.Unmarshal(payload, &r)
		return r.TxID != nil && *r.TxID != 0
	case "DataTransfer":
		var r struct {
			Vendor fstr `json:"vendorId"`
			ID     fstr `json:"messageId"`
		}
		_ = json.Unmarshal(payload, &r)
		if eq(string(r.ID), "CT-StationCurrentInformation") {
			return c.dtLogged.CompareAndSwap(false, true) // once per connection
		}
	}
	return true
}

// Call sends one request and waits for the answer; calls on a connection are serialized.
func (c *conn) Call(ctx context.Context, action string, req, resp any) error {
	c.callMu.Lock()
	defer c.callMu.Unlock()
	id := msgID()
	p := &pendingCall{action: action, ch: make(chan callResult, 1)}
	c.pendMu.Lock()
	c.pending[id] = p
	c.pendMu.Unlock()
	defer func() {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
	}()
	if err := c.send([]any{2, id, action, req}, action); err != nil {
		return ErrOffline
	}
	t := time.NewTimer(c.srv.CallTimeout)
	defer t.Stop()
	select {
	case r := <-p.ch:
		if r.err != nil {
			return r.err
		}
		if resp != nil {
			return json.Unmarshal(r.payload, resp)
		}
		return nil
	case <-t.C:
		return ErrTimeout
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return ErrOffline
	}
}

var (
	ErrOffline = &store.Err{Code: 409, Msg: "The charger is offline"}
	ErrTimeout = &store.Err{Code: 504, Msg: "The charger did not answer in time"}
)

// call finds the connection of a charger and sends a request.
func (s *Server) call(ctx context.Context, cp, action string, req, resp any) error {
	s.mu.Lock()
	c := s.conns[cp]
	s.mu.Unlock()
	if c == nil {
		return ErrOffline
	}
	return c.Call(ctx, action, req, resp)
}
