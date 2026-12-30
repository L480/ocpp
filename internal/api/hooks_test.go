package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/notify"
	"github.com/L480/plugkeeper/internal/store"
)

type hookWB struct {
	fakeWB
	mu    sync.Mutex
	res   string
	err   error
	calls [][3]any
}

func (f *hookWB) StartByHook(_ context.Context, cp string, conn int, card int64) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, [3]any{cp, conn, card})
	return f.res, f.err
}

type hookEnv struct {
	*env
	wb   *hookWB
	card int64
	logs *bytes.Buffer
}

func newHookEnv(t *testing.T) *hookEnv {
	t.Helper()
	loc, _ := time.LoadLocation("Europe/Berlin")
	st, err := store.Open(t.TempDir(), loc)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	st.Now = func() time.Time { return e.now }
	wb := &hookWB{fakeWB: fakeWB{online: map[string]bool{"WB1": true}}, res: store.HookStarted}
	api := &Server{St: st, WB: wb, Version: "1.2.3", AllowedHosts: []string{"plugkeeper.example.org"}, Notify: notify.New(st, email.Config{}, nil)}
	e.srv = httptest.NewServer(api.Handler())
	logs := &bytes.Buffer{}
	log.SetOutput(&lockedWriter{w: logs})
	t.Cleanup(func() { log.SetOutput(io.Discard); e.srv.Close(); st.Close() })
	if err := st.CreateCP(bg, "WB1", "Garage"); err != nil {
		t.Fatal(err)
	}
	p, _ := st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	card, err := st.CreateCard(bg, "04A1B2C3", "Fob", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return &hookEnv{env: e, wb: wb, card: card, logs: logs}
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

type hookReply struct {
	code int
	hdr  http.Header
	body string
}

func (e *hookEnv) create(name string) (id int64, token string) {
	e.t.Helper()
	var r struct {
		ID    int64  `json:"id"`
		Token string `json:"token"`
	}
	if c := e.post("/api/v1/start-hooks", map[string]any{"name": name, "charge_point": "WB1", "card_id": e.card}, &r); c != 201 || r.Token == "" {
		e.t.Fatalf("create: %d", c)
	}
	return r.ID, r.Token
}

func (e *hookEnv) call(path, auth string, extra ...string) hookReply {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(`{"card_id":99,"junk":`))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		if extra[i] == "Host" {
			req.Host = extra[i+1]
		} else {
			req.Header.Set(extra[i], extra[i+1])
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	resp.Header.Del("Date")
	return hookReply{resp.StatusCode, resp.Header, string(b)}
}

func TestHookResultStatusCodes(t *testing.T) {
	e := newHookEnv(t)
	id, tok := e.create("Car")
	path := "/hooks/start/" + itoa(id)
	for res, code := range map[string]int{store.HookStarted: 200, store.HookAlreadyStarted: 200, store.HookBusy: 409, store.HookNotPluggedIn: 409,
		store.HookCardRefused: 409, store.HookRejected: 409, store.HookOffline: 503} {
		e.wb.res = res
		r := e.call(path, "Bearer "+tok)
		if r.code != code || strings.TrimSpace(r.body) != `{"result":"`+res+`"}` {
			t.Fatalf("%s: %d %s", res, r.code, r.body)
		}
	}
	e.wb.err = errors.New("database is on fire")
	r := e.call(path, "bearer "+tok)
	if r.code != 500 || strings.TrimSpace(r.body) != `{"result":"error"}` {
		t.Fatalf("%d %s", r.code, r.body)
	}
	if !strings.Contains(e.logs.String(), "database is on fire") {
		t.Fatal("internal error not logged")
	}
	last := e.calls(id)
	if last != store.HookError {
		t.Fatalf("recorded %q", last)
	}
	if got := e.wb.calls[0]; got != [3]any{"WB1", 1, e.card} {
		t.Fatalf("%v", got)
	}
}

func (e *hookEnv) calls(id int64) string {
	h, err := e.st.GetHook(bg, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return h.LastResult
}

func TestHookUnauthorizedIsIndistinguishable(t *testing.T) {
	e := newHookEnv(t)
	id, tok := e.create("Car")
	id2, tok2 := e.create("Off")
	if c := e.do2("PATCH", "/api/v1/start-hooks/"+itoa(id2), `{"enabled":false}`); c != 200 {
		t.Fatal(c)
	}
	replies := []hookReply{
		e.call("/hooks/start/9999", "Bearer "+tok),
		e.call("/hooks/start/abc", "Bearer "+tok),
		e.call("/hooks/start/-1", "Bearer "+tok),
		e.call("/hooks/start/"+itoa(id), "Bearer wrong"),
		e.call("/hooks/start/"+itoa(id), ""),
		e.call("/hooks/start/"+itoa(id), "Basic "+tok),
		e.call("/hooks/start/"+itoa(id2), "Bearer "+tok2),
		e.call("/hooks/start/"+itoa(id2), "Bearer "+tok),
	}
	for i, r := range replies {
		if r.code != 401 || r.hdr.Get("WWW-Authenticate") != "Bearer" || r.body != replies[0].body || !headersEqual(r.hdr, replies[0].hdr) {
			t.Fatalf("reply %d differs: %+v vs %+v", i, r, replies[0])
		}
	}
	if len(e.wb.calls) != 0 {
		t.Fatal("an unauthenticated call reached the wallbox")
	}
}

func headersEqual(a, b http.Header) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func (e *hookEnv) do2(method, path, body string) int {
	c, _ := e.do(method, path, body)
	return c
}

func TestHookFailureLimit(t *testing.T) {
	e := newHookEnv(t)
	id, tok := e.create("Car")
	path := "/hooks/start/" + itoa(id)
	for i := 1; i <= 10; i++ {
		if r := e.call(path, "Bearer nope"); r.code != 401 {
			t.Fatalf("failure %d: %d", i, r.code)
		}
	}
	r := e.call(path, "Bearer nope")
	if r.code != 429 || r.hdr.Get("Retry-After") != "60" || strings.TrimSpace(r.body) != `{"result":"rate_limited"}` {
		t.Fatalf("%+v", r)
	}
	if r := e.call(path, "Bearer "+tok); r.code != 200 {
		t.Fatalf("valid token under attack: %d", r.code)
	}
	if r := e.call("/hooks/start/9999", "Bearer nope"); r.code != 401 {
		t.Fatalf("another id shares the limit: %d", r.code)
	}
	e.now = e.now.Add(61 * time.Second)
	if r := e.call(path, "Bearer nope"); r.code != 401 {
		t.Fatalf("after a minute: %d", r.code)
	}
	for i := 0; i < 10; i++ {
		e.call("/hooks/start/x", "Bearer nope")
	}
	if r := e.call("/hooks/start/y", "Bearer nope"); r.code != 429 {
		t.Fatalf("non-numeric ids share one limit: %d", r.code)
	}
}

func TestHookLimiterCap(t *testing.T) {
	var l hookLimit
	now := time.Now()
	for i := int64(1); i <= hookMaxIDs; i++ {
		if l.fail(i, now) {
			t.Fatal("limited too early")
		}
	}
	if !l.fail(hookMaxIDs+1, now) {
		t.Fatal("a new id got in although the map is full")
	}
	if l.fail(1, now) {
		t.Fatal("a known id is still counted")
	}
	if l.fail(hookMaxIDs+1, now.Add(2*hookWindow)) {
		t.Fatal("expired entries were not dropped")
	}
}

func TestHookTokenNeverLeaks(t *testing.T) {
	e := newHookEnv(t)
	id, tok := e.create("Car")
	e.call("/hooks/start/"+itoa(id), "Bearer "+tok)
	e.call("/hooks/start/"+itoa(id), "Bearer "+tok+"x")
	var rot struct{ Token string }
	if c := e.post("/api/v1/start-hooks/"+itoa(id)+"/rotate", nil, &rot); c != 200 || rot.Token == "" || rot.Token == tok {
		t.Fatal(c)
	}
	if r := e.call("/hooks/start/"+itoa(id), "Bearer "+tok); r.code != 401 {
		t.Fatalf("old token after rotate: %d", r.code)
	}
	for _, p := range []string{"/api/v1/start-hooks", "/api/v1/start-hooks/" + itoa(id), "/api/v1/changes?limit=1000", "/api/v1/charge-points", "/api/v1/overview", "/metrics"} {
		_, b := e.do("GET", p, nil)
		if bytes.Contains(b, []byte(tok)) || bytes.Contains(b, []byte(rot.Token)) {
			t.Fatalf("token in %s", p)
		}
	}
	if s := e.logs.String(); strings.Contains(s, tok) || strings.Contains(s, rot.Token) || strings.Contains(s, "Authorization") {
		t.Fatalf("token in the log: %s", s)
	}
}

func TestHookMetricsAndActor(t *testing.T) {
	e := newHookEnv(t)
	id, tok := e.create("Car")
	_, b := e.do("GET", "/metrics", nil)
	for _, r := range store.HookResults {
		if !strings.Contains(string(b), `plugkeeper_start_hook_calls_total{result="`+r+`"} 0`) {
			t.Fatalf("series %s missing: %s", r, b)
		}
	}
	for _, res := range []string{store.HookStarted, store.HookStarted, store.HookBusy} {
		e.wb.res = res
		e.call("/hooks/start/"+itoa(id), "Bearer "+tok)
	}
	e.call("/hooks/start/"+itoa(id), "Bearer wrong")
	_, b = e.do("GET", "/metrics", nil)
	for _, w := range []string{`{result="started"} 2`, `{result="busy"} 1`, `{result="offline"} 0`} {
		if !strings.Contains(string(b), "plugkeeper_start_hook_calls_total"+w) {
			t.Fatalf("%s: %s", w, b)
		}
	}
	var ch []store.Change
	e.get("/api/v1/changes?entity=start_hook&limit=100", &ch)
	n := 0
	for _, c := range ch {
		if c.Action == "call" && c.Actor == "hook:Car" {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d call entries: %+v", n, ch)
	}
	var h []store.StartHook
	e.get("/api/v1/start-hooks", &h)
	if len(h) != 1 || h[0].LastResult != store.HookBusy || h[0].LastUsedAt == nil {
		t.Fatalf("%+v", h)
	}
}

func TestHookGuards(t *testing.T) {
	e := newHookEnv(t)
	id, tok := e.create("Car")
	path := "/hooks/start/" + itoa(id)
	if r := e.call(path, "Bearer "+tok, "Host", "evil.example"); r.code != 403 {
		t.Fatalf("foreign host: %d", r.code)
	}
	if r := e.call(path, "Bearer "+tok, "Host", "plugkeeper.example.org"); r.code != 200 {
		t.Fatalf("allowed host: %d", r.code)
	}
	if r := e.call(path, "Bearer "+tok, "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"); r.code != 403 {
		t.Fatalf("cross-origin: %d", r.code)
	}
	if len(e.wb.calls) != 1 {
		t.Fatalf("%d calls reached the wallbox", len(e.wb.calls))
	}
}

func TestHookManagementRoundTrip(t *testing.T) {
	e := newHookEnv(t)
	var h struct {
		store.StartHook
		Token string `json:"token"`
	}
	if c := e.post("/api/v1/start-hooks", map[string]any{"name": " Car ", "charge_point": "WB1", "card_id": e.card}, &h); c != 201 || h.Name != "Car" || h.Connector != 1 || h.Token == "" || !h.Enabled {
		t.Fatalf("%d %+v", c, h)
	}
	if c, _ := e.do("POST", "/api/v1/start-hooks", map[string]any{"name": "car", "charge_point": "WB1", "card_id": e.card}); c != 409 {
		t.Fatalf("duplicate: %d", c)
	}
	if c, _ := e.do("POST", "/api/v1/start-hooks", map[string]any{"name": "x", "charge_point": "NOPE", "card_id": e.card}); c != 400 {
		t.Fatalf("unknown charger: %d", c)
	}
	if c, _ := e.do("POST", "/api/v1/start-hooks", `{"name":"x","bogus":1}`); c != 400 {
		t.Fatalf("unknown field: %d", c)
	}
	p := "/api/v1/start-hooks/" + itoa(h.ID)
	var g store.StartHook
	if c, b := e.do("PATCH", p, `{"name":"Other","enabled":false,"connector":2}`); c != 200 || json.Unmarshal(b, &g) != nil || g.Name != "Other" || g.Enabled || g.Connector != 2 || strings.Contains(string(b), "token") {
		t.Fatalf("%d %s", c, b)
	}
	if c, _ := e.do("PATCH", "/api/v1/start-hooks/999", `{}`); c != 404 {
		t.Fatalf("%d", c)
	}
	if c, b := e.do("DELETE", p, nil); c != 200 || strings.TrimSpace(string(b)) != `{"ok":true}` {
		t.Fatalf("%d %s", c, b)
	}
	if c, _ := e.do("DELETE", p, nil); c != 404 {
		t.Fatalf("%d", c)
	}
	var l []store.StartHook
	if e.get("/api/v1/start-hooks", &l); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
}
