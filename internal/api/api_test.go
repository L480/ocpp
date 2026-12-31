package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/notify"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/ocpp"
	"github.com/L480/plugkeeper/internal/store"
)

type fakeWB struct {
	online   map[string]bool
	noSmart  bool // the charger has no Smart Charging
	state    string
	changes  []store.CurrentChange // what start and current commands carried
	set      store.Current
	setErr   error
	chRes    string // answer of ChangeByLink
	reported *int64 // what the charger says it applies
	checked  *int64 // answer of CheckLimit
	checkErr error
}

func (f *fakeWB) Online(id string) bool { return f.online[id] }
func (f *fakeWB) RemoteStart(_ context.Context, _ string, _ int, _ string, ch store.CurrentChange) error {
	f.changes = append(f.changes, ch)
	return nil
}
func (f *fakeWB) SetCurrent(_ context.Context, _ string, _ int64, ch store.CurrentChange) (store.Current, error) {
	f.changes = append(f.changes, ch)
	return f.set, f.setErr
}
func (f *fakeWB) CurrentState(string, int64) string {
	if f.state != "" {
		return f.state
	}
	return "applied"
}
func (f *fakeWB) CurrentReported(string, int64) *int64 { return f.reported }
func (f *fakeWB) DefaultState(_ string, _ []store.ConfigKey, max *int64) string {
	if max == nil {
		return ""
	}
	return "applied"
}
func (f *fakeWB) CheckLimit(context.Context, string, int) (*int64, error) {
	return f.checked, f.checkErr
}
func (f *fakeWB) StopAfterByLink(_ context.Context, _ string, _ store.Card, ch store.CurrentChange) (string, error) {
	f.changes = append(f.changes, ch)
	return store.LinkChanged, nil
}
func (f *fakeWB) SmartCharging(string, []store.ConfigKey) bool { return !f.noSmart }
func (f *fakeWB) ChangeByLink(_ context.Context, _ string, _ store.Card, ch store.CurrentChange) (string, error) {
	f.changes = append(f.changes, ch)
	if f.chRes != "" {
		return f.chRes, nil
	}
	return store.LinkChanged, nil
}
func (f *fakeWB) RemoteStop(context.Context, string, int64) error { return nil }
func (f *fakeWB) Unlock(context.Context, string, int) error       { return nil }
func (f *fakeWB) Reset(context.Context, string, string) error     { return ocpp.ErrOffline }
func (f *fakeWB) ChangeAvailability(context.Context, string, int, string) (string, error) {
	return "Accepted", nil
}
func (f *fakeWB) ClearCache(context.Context, string) error                     { return nil }
func (f *fakeWB) Trigger(context.Context, string, string, int) error           { return nil }
func (f *fakeWB) GetConfig(context.Context, string) ([]store.ConfigKey, error) { return nil, nil }
func (f *fakeWB) ChangeConfig(context.Context, string, string, string) (string, error) {
	return "Accepted", nil
}
func (f *fakeWB) ApplyRecommended(context.Context, string) ([]ocpp.KeyResult, error) {
	return nil, nil
}
func (f *fakeWB) SyncList(context.Context, string) (string, error) { return "in sync", nil }
func (f *fakeWB) NotifyCardsChanged(bool)                          {}
func (f *fakeWB) StartByLink(context.Context, string, store.Card, store.CurrentChange) (string, error) {
	return store.HookStarted, nil
}
func (f *fakeWB) StopByLink(context.Context, string, store.Card) (string, error) {
	return store.LinkStopped, nil
}
func (f *fakeWB) StartByHook(context.Context, string, int, int64) (string, error) {
	return store.HookStarted, nil
}

type env struct {
	t   *testing.T
	st  *store.Store
	srv *httptest.Server
	now time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	loc, _ := time.LoadLocation("Europe/Berlin")
	st, err := store.Open(t.TempDir(), loc)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	st.Now = func() time.Time { return e.now }
	api := &Server{St: st, WB: &fakeWB{online: map[string]bool{"WB1": true}}, Version: "1.2.3", AllowedHosts: []string{"plugkeeper.example.org"}, Notify: notify.New(st, email.Config{}, nil)}
	e.srv = httptest.NewServer(api.Handler())
	t.Cleanup(func() { e.srv.Close(); st.Close() })
	if err := st.CreateCP(bg, "WB1", "Garage"); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) do(method, path string, body any, hdr ...string) (int, []byte) {
	e.t.Helper()
	var rd io.Reader
	if s, ok := body.(string); ok {
		rd = strings.NewReader(s)
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i] == "Host" {
			req.Host = hdr[i+1]
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (e *env) get(path string, v any) int {
	e.t.Helper()
	code, b := e.do("GET", path, nil)
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			e.t.Fatalf("%s: %v: %s", path, err, b)
		}
	}
	return code
}

func (e *env) post(path string, body any, v any) int {
	e.t.Helper()
	code, b := e.do("POST", path, body)
	if v != nil {
		_ = json.Unmarshal(b, v)
	}
	return code
}

var bg = context.Background()

func i64(v int64) *int64 { return &v }

// seed: Anna with card AB12, default price 30 ct, sessions around the Berlin local-day boundaries.
func (e *env) seed() (person int64) {
	p, err := e.st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.CreateCard(bg, "AB12", "Key fob", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.AddPrice(bg, "default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), ""); err != nil {
		e.t.Fatal(err)
	}
	charge := func(from, to int64, at time.Time) {
		o, err := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "AB12", MeterStart: from, TS: at, HasTS: true})
		if err != nil {
			e.t.Fatal(err)
		}
		if err := e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: o.ID, MeterStop: to, TS: at.Add(time.Hour), HasTS: true}); err != nil {
			e.t.Fatal(err)
		}
	}
	charge(0, 1000, time.Date(2025, 12, 31, 22, 59, 0, 0, time.UTC)) // 23:59 local, outside
	charge(1000, 3000, time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC))
	charge(3000, 8000, time.Date(2026, 3, 31, 21, 59, 0, 0, time.UTC)) // 23:59 CEST, inside
	charge(8000, 9000, time.Date(2026, 3, 31, 22, 0, 0, 0, time.UTC))  // 00:00 CEST, outside
	return p
}

type sessionsResp struct {
	Items  []store.Session `json:"items"`
	Totals store.Totals    `json:"totals"`
}

func TestCardSessionsOverPeriod(t *testing.T) {
	e := newEnv(t)
	e.seed()
	var r sessionsResp
	if c := e.get("/api/v1/sessions?card=ab12&from=2026-01-01&to=2026-03-31&limit=1", &r); c != 200 {
		t.Fatal(c)
	}
	if r.Totals.Count != 2 || r.Totals.EnergyWh != 7000 || r.Totals.AmountCents != 210 || len(r.Items) != 1 {
		t.Fatalf("%+v items=%d", r.Totals, len(r.Items))
	}
	it := r.Items[0]
	if it.EnergyWh != 5000 || *it.PriceE4 != 3000 || *it.AmountCents != 150 || it.UID != "AB12" {
		t.Fatalf("%+v", it)
	}
	var byID sessionsResp
	e.get("/api/v1/sessions?card=1&from=2026-01-01&to=2026-03-31", &byID)
	if byID.Totals.Count != 2 {
		t.Fatalf("by id: %+v", byID.Totals)
	}
	if c := e.get("/api/v1/sessions?card=NOPE", nil); c != 404 {
		t.Fatalf("unknown card: %d", c)
	}
	if c := e.get("/api/v1/sessions?card=999", nil); c != 404 {
		t.Fatalf("unknown id: %d", c)
	}
	var r3 sessionsResp
	e.get("/api/v1/sessions?card=AB12&from=2025-12-31T23:00:00Z&to=2025-12-31T23:00:00Z", &r3)
	if r3.Totals.Count != 1 {
		t.Fatalf("rfc3339 inclusive: %+v", r3.Totals)
	}
	if c, b := e.do("GET", "/api/v1/sessions?from=yesterday", nil); c != 400 || !strings.Contains(string(b), `"error"`) {
		t.Fatalf("%d %s", c, b)
	}
}

func TestSecurity(t *testing.T) {
	e := newEnv(t)
	if c, _ := e.do("GET", "/api/v1/meta", nil, "Host", "evil.example"); c != 403 {
		t.Fatalf("rebinding host: %d", c)
	}
	if c, _ := e.do("GET", "/api/v1/meta", nil, "Host", "plugkeeper.example.org"); c != 200 {
		t.Fatalf("allowed host: %d", c)
	}
	code, body := e.do("POST", "/api/v1/people", map[string]string{"name": "X"}, "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site")
	if code != 403 || !strings.Contains(string(body), "error") {
		t.Fatalf("cross-origin write: %d %s", code, body)
	}
	if c, _ := e.do("POST", "/api/v1/people", map[string]string{"name": "X"}); c != 201 {
		t.Fatalf("plain write: %d", c)
	}
	if c, _ := e.do("POST", "/api/v1/people", `{"name":"Y","bogus":1}`); c != 400 {
		t.Fatalf("unknown field: %d", c)
	}
	if c, _ := e.do("POST", "/api/v1/people", `{"name":"`+strings.Repeat("a", 2<<20)+`"}`); c != 413 {
		t.Fatalf("body limit: %d", c)
	}
	if c, _ := e.do("POST", "/api/v1/people", map[string]string{"name": "x"}); c != 409 {
		t.Fatalf("duplicate: %d", c)
	}
	if c, b := e.do("GET", "/api/v1/nope", nil); c != 404 || !strings.Contains(string(b), "error") {
		t.Fatalf("%d %s", c, b)
	}
	resp, _ := http.Get(e.srv.URL + "/healthz")
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe-inline") || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers: %q", csp)
	}
}

func TestAuditActor(t *testing.T) {
	e := newEnv(t)
	e.do("POST", "/api/v1/people", map[string]string{"name": "Anna"}, "Cf-Access-Authenticated-User-Email", "admin@example.org")
	var ch []store.Change
	e.get("/api/v1/changes?entity=person", &ch)
	if len(ch) != 1 || ch[0].Actor != "admin@example.org" || ch[0].Action != "create" {
		t.Fatalf("%+v", ch)
	}
}

func TestPortsAreSeparate(t *testing.T) {
	e := newEnv(t)
	oc := httptest.NewServer((&ocpp.Server{St: e.st}).Handler())
	defer oc.Close()
	resp, _ := http.Get(oc.URL + "/api/v1/meta")
	if resp.StatusCode == 200 {
		t.Fatal("OCPP port serves the API")
	}
	resp, _ = http.Get(oc.URL + "/healthz")
	if resp.StatusCode == 200 {
		t.Fatal("OCPP port serves healthz")
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/WB1", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode == http.StatusSwitchingProtocols {
		t.Fatal("HTTP port speaks OCPP")
	}
}

func TestPriceDryRunAndHistory(t *testing.T) {
	e := newEnv(t)
	e.seed()
	var pv store.PricePreview
	body := map[string]any{"scope": "default", "price_e4": 4000, "valid_from": "2026-01-01", "label": "New supplier"}
	if c := e.post("/api/v1/prices?dry_run=1", body, &pv); c != 200 {
		t.Fatal(c)
	}
	if pv.Changed != 3 || pv.OldCents != 240 || pv.NewCents != 320 {
		t.Fatalf("preview %+v", pv)
	}
	var h []store.Price
	e.get("/api/v1/prices?scope=default", &h)
	if len(h) != 1 {
		t.Fatalf("dry run stored something: %d", len(h))
	}
	if c := e.post("/api/v1/prices", body, nil); c != 201 {
		t.Fatal(c)
	}
	e.get("/api/v1/prices?scope=default", &h)
	if len(h) != 2 || h[0].Label != "New supplier" || h[0].ValidTo != nil || h[1].ValidTo == nil {
		t.Fatalf("%+v", h)
	}
	var r sessionsResp
	e.get("/api/v1/sessions?card=AB12&from=2026-03-31&to=2026-03-31", &r)
	if *r.Items[0].PriceE4 != 4000 {
		t.Fatal("new price not applied to an unbilled session")
	}
}

func TestStatementsViaAPI(t *testing.T) {
	e := newEnv(t)
	p := e.seed()
	var pv store.Preview
	if c := e.post("/api/v1/statements/preview", map[string]any{"person_id": p, "end_date": "2026-12-31"}, &pv); c != 200 || len(pv.Items) != 4 || pv.TotalCents != 270 {
		t.Fatalf("%d %+v", c, pv)
	}
	var st store.Statement
	if c := e.post("/api/v1/statements", map[string]any{"person_id": p, "end_date": "2026-12-31"}, &st); c != 201 || st.Number != "2026-001" {
		t.Fatalf("%d %+v", c, st)
	}
	if c := e.post("/api/v1/statements", map[string]any{"person_id": p, "end_date": "2026-12-31"}, nil); c != 409 {
		t.Fatalf("second statement: %d", c)
	}
	var s2 store.Statement
	e.post("/api/v1/statements/1/paid", nil, &s2)
	if s2.Status != "paid" {
		t.Fatalf("%+v", s2)
	}
	e.post("/api/v1/statements/1/cancel", nil, &s2)
	if s2.Status != "cancelled" || len(s2.Items) != 4 {
		t.Fatalf("%+v", s2)
	}
	if c := e.post("/api/v1/statements/1/paid", nil, nil); c != 409 {
		t.Fatalf("paid after cancel: %d", c)
	}
}

func TestOverviewAndCommands(t *testing.T) {
	e := newEnv(t)
	e.seed()
	var ov struct {
		CP       []cpView       `json:"charge_points"`
		Warnings map[string]any `json:"warnings"`
		Months   struct {
			Keys []string `json:"keys"`
		} `json:"months"`
	}
	if c := e.get("/api/v1/overview", &ov); c != 200 {
		t.Fatal(c)
	}
	if len(ov.CP) != 1 || !ov.CP[0].Online || len(ov.Months.Keys) != 12 || ov.Months.Keys[11] != "2026-06" || ov.Warnings["default_price_missing"] != false {
		t.Fatalf("%+v", ov)
	}
	var res map[string]any
	if c := e.post("/api/v1/charge-points/WB1/reset", map[string]string{"type": "soft"}, &res); c != 409 || res["error"] != "The charger is offline" {
		t.Fatalf("%d %v", c, res)
	}
	if c := e.post("/api/v1/charge-points/WB1/start", map[string]any{"connector": 1, "card_id": 1}, nil); c != 200 {
		t.Fatal(c)
	}
	if c := e.post("/api/v1/charge-points/NOPE/start", map[string]any{}, nil); c != 404 {
		t.Fatal(c)
	}
	if c, _ := e.do("DELETE", "/api/v1/charge-points/WB1", nil); c != 409 {
		t.Fatalf("delete with sessions: %d", c)
	}
	var ch []store.Change
	e.get("/api/v1/changes?entity=charge_point", &ch)
	if len(ch) == 0 {
		t.Fatal("commands not audited")
	}
}

func TestMetrics(t *testing.T) {
	e := newEnv(t)
	e.seed()
	_, _ = e.st.CreatePerson(bg, store.PersonIn{Name: "Ben \"The\" B\\n\nx"})
	_ = e.st.SetStatus(bg, "WB1", store.StatusIn{Connector: 1, Status: "Charging", ErrorCode: "NoError"})
	_ = e.st.SetStatus(bg, "WB1", store.StatusIn{Connector: 0, Status: "Faulted", ErrorCode: "GroundFailure"})
	if _, err := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "AB12", MeterStart: 9000, TS: e.now, HasTS: true}); err != nil {
		t.Fatal(err)
	}
	code, b := e.do("GET", "/metrics", nil)
	out := string(b)
	if code != 200 {
		t.Fatal(code)
	}
	for _, want := range []string{
		`plugkeeper_build_info{version="1.2.3"} 1`,
		`plugkeeper_charge_point_connected{charge_point="WB1"} 1`,
		`plugkeeper_connector_status{charge_point="WB1",connector="1",status="Charging"} 1`,
		`plugkeeper_connector_error{charge_point="WB1",connector="0",error_code="GroundFailure"} 1`,
		`plugkeeper_session_active{charge_point="WB1",connector="1"} 1`,
		`plugkeeper_session_energy_wh{charge_point="WB1",connector="1"} 0`,
		`plugkeeper_energy_wh_total{person="Anna"} 9000`,
		`plugkeeper_sessions_total{person="Anna"} 4`,
		`plugkeeper_sessions_total{person="Ben \"The\" B\\n\nx"} 0`,
		`plugkeeper_unattributed_energy_wh_total{charge_point="WB1"} `,
		`plugkeeper_sessions_needs_review 0`,
		`plugkeeper_rejected_cards_total 0`,
		"# TYPE plugkeeper_energy_wh_total counter",
		"# TYPE plugkeeper_session_active gauge",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, `error_code="NoError"`) {
		t.Error("NoError reported as error")
	}
	if strings.Contains(out, "AB12") {
		t.Error("card UID leaked into metrics")
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(l, "#") {
			continue
		}
		if i := strings.LastIndex(l, " "); i < 0 || strings.ContainsAny(l[i+1:], " \n") {
			t.Errorf("bad line %q", l)
		}
	}
}

func TestIgnoreOrphanSession(t *testing.T) {
	e := newEnv(t)
	e.now = e.now.Add(time.Hour) // the charger was added before this stop
	if err := e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: 99, MeterStop: 500, TS: e.now, HasTS: true, UID: "ZZ99"}); err != nil {
		t.Fatal(err)
	}
	var l sessionsResp
	e.get("/api/v1/sessions?review=1", &l)
	if len(l.Items) != 1 {
		t.Fatalf("%+v", l)
	}
	id := l.Items[0].ID
	var det struct {
		Version string `json:"version"`
	}
	e.get(fmt.Sprintf("/api/v1/sessions/%d", id), &det)
	if c := e.post(fmt.Sprintf("/api/v1/sessions/%d/ignore", id), map[string]string{"version": det.Version}, nil); c != 200 {
		t.Fatalf("ignore: %d", c)
	}
	e.get("/api/v1/sessions?review=1", &l)
	if len(l.Items) != 0 {
		t.Fatalf("still in review: %+v", l)
	}
	e.get(fmt.Sprintf("/api/v1/sessions/%d", id), &det)
	if c := e.post(fmt.Sprintf("/api/v1/sessions/%d/ignore", id), map[string]string{"version": det.Version}, nil); c != 409 {
		t.Fatalf("second ignore: %d", c)
	}
}

// P2-4: a rejected person request leaves nothing behind
func TestCreatePersonIsOneStep(t *testing.T) {
	e := newEnv(t)
	if c, _ := e.do("POST", "/api/v1/people", map[string]any{"name": "Anna", "email": "invalid", "monthly_email": true}); c != 400 {
		t.Fatalf("%d", c)
	}
	var l []store.Person
	e.get("/api/v1/people?archived=1", &l)
	if len(l) != 0 {
		t.Fatalf("%+v", l)
	}
	if c, _ := e.do("POST", "/api/v1/people", map[string]any{"name": "Anna", "email": "a@example.org", "monthly_email": true}); c != 201 {
		t.Fatalf("%d", c)
	}
}

// P3-3: card_uid is exact, card_id is the id, card tries the UID first
func TestCardFilterIsUnambiguous(t *testing.T) {
	e := newEnv(t)
	p, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	e.st.AddPrice(bg, "default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "")
	first, _ := e.st.CreateCard(bg, "AB12", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	second, _ := e.st.CreateCard(bg, "1", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if first != 1 || second != 2 {
		t.Fatal(first, second)
	}
	for i, uid := range []string{"AB12", "1"} {
		o, _ := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: uid, MeterStart: int64(i) * 1000, TS: e.now.Add(time.Duration(i) * 3 * time.Hour), HasTS: true})
		_ = e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: o.ID, MeterStop: int64(i)*1000 + 500, TS: e.now.Add(time.Duration(i)*3*time.Hour + time.Hour), HasTS: true})
	}
	var r sessionsResp
	e.get("/api/v1/sessions?card_id=1", &r)
	if len(r.Items) != 1 || r.Items[0].UID != "AB12" {
		t.Fatalf("card_id: %+v", r.Items)
	}
	e.get("/api/v1/sessions?card_uid=1", &r)
	if len(r.Items) != 1 || r.Items[0].UID != "1" {
		t.Fatalf("card_uid: %+v", r.Items)
	}
	e.get("/api/v1/sessions?card=1", &r) // UID first
	if len(r.Items) != 1 || r.Items[0].UID != "1" {
		t.Fatalf("card: %+v", r.Items)
	}
	if c := e.get("/api/v1/sessions?card_id=99", nil); c != 404 {
		t.Fatalf("%d", c)
	}
}

// e): names without a dot (container names) pass the host check, public-looking names need ALLOWED_HOSTS
func TestHostCheckAllowsShortNames(t *testing.T) {
	e := newEnv(t)
	for host, want := range map[string]int{"plugkeeper:8080": 200, "plugkeeper": 200, "localhost:8080": 200, "10.0.0.2:8080": 200, "[::1]:8080": 200, "plugkeeper.example.org": 200, "evil.example": 403, "plugkeeper.evil.example:8080": 403} {
		if c, _ := e.do("GET", "/healthz", nil, "Host", host); c != want {
			t.Errorf("%s: %d, want %d", host, c, want)
		}
	}
}

// P2-11, i), h): ignored sessions never need attention; counters and the overview use billing's rule
func TestAttentionExcludesIgnoredAndCountsFinished(t *testing.T) {
	e := newEnv(t)
	e.seed()
	e.now = e.now.Add(time.Hour)
	if err := e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: 99, MeterStop: 500, TS: e.now, HasTS: true, UID: "ZZ99"}); err != nil {
		t.Fatal(err)
	}
	var ov struct {
		Warnings map[string]any `json:"warnings"`
	}
	e.get("/api/v1/overview", &ov)
	if ov.Warnings["unassigned"].(float64) != 1 || ov.Warnings["needs_review"].(float64) != 1 {
		t.Fatalf("%+v", ov.Warnings)
	}
	var l sessionsResp
	e.get("/api/v1/sessions?review=1", &l)
	var det struct {
		Version string `json:"version"`
	}
	e.get(fmt.Sprintf("/api/v1/sessions/%d", l.Items[0].ID), &det)
	if c := e.post(fmt.Sprintf("/api/v1/sessions/%d/ignore", l.Items[0].ID), map[string]string{"version": det.Version}, nil); c != 200 {
		t.Fatalf("%d", c)
	}
	e.get("/api/v1/overview", &ov)
	if ov.Warnings["unassigned"].(float64) != 0 || ov.Warnings["needs_review"].(float64) != 0 {
		t.Fatalf("ignored session still warned: %+v", ov.Warnings)
	}
	e.get("/api/v1/sessions?person=none", &l)
	if len(l.Items) != 0 {
		t.Fatalf("ignored session listed as unassigned: %+v", l.Items)
	}
	_, m := e.do("GET", "/metrics", nil)
	if !strings.Contains(string(m), "plugkeeper_sessions_needs_review 0") || !strings.Contains(string(m), "plugkeeper_sessions_late_energy 0") {
		t.Fatalf("%s", m)
	}
}

// i): finished sessions count in the overview and in the energy counter whatever their review state; a missing price is listed
func TestOverviewAndCountersUseBillingsRule(t *testing.T) {
	e := newEnv(t)
	p, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	if _, err := e.st.CreateCard(bg, "AB12", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	o, _ := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "AB12", MeterStart: 1000, TS: e.now.Add(-2 * time.Hour), HasTS: true})
	_ = e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: o.ID, MeterStop: 3000, TS: e.now.Add(-time.Hour), HasTS: true})
	var ov struct {
		Unbilled []struct {
			NoPrice int `json:"no_price"`
			Count   int `json:"count"`
		} `json:"unbilled"`
	}
	e.get("/api/v1/overview", &ov)
	if len(ov.Unbilled) != 1 || ov.Unbilled[0].NoPrice != 1 {
		t.Fatalf("%+v", ov.Unbilled)
	}
	_, m := e.do("GET", "/metrics", nil)
	if !strings.Contains(string(m), `plugkeeper_energy_wh_total{person="Anna"} 2000`) {
		t.Fatalf("%s", m)
	}
}

// the average price of the month must not count energy without a price
func TestOverviewMonthEnergyWithAPrice(t *testing.T) {
	e := newEnv(t)
	p, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	if _, err := e.st.CreateCard(bg, "AB12", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	o, _ := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "AB12", MeterStart: 1000, TS: e.now.Add(-2 * time.Hour), HasTS: true})
	_ = e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: o.ID, MeterStop: 3000, TS: e.now.Add(-time.Hour), HasTS: true})
	var ov struct {
		Month struct {
			People []struct {
				EnergyWh int64 `json:"energy_wh"`
				PricedWh int64 `json:"priced_wh"`
			} `json:"people"`
		} `json:"month"`
	}
	e.get("/api/v1/overview", &ov)
	if len(ov.Month.People) != 1 || ov.Month.People[0].EnergyWh != 2000 || ov.Month.People[0].PricedWh != 0 {
		t.Fatalf("without a price: %+v", ov.Month.People)
	}
	if _, err := e.st.AddPrice(bg, "default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), ""); err != nil {
		t.Fatal(err)
	}
	e.get("/api/v1/overview", &ov)
	if ov.Month.People[0].PricedWh != 2000 {
		t.Fatalf("with a price: %+v", ov.Month.People)
	}
}

// R16: an ignored session is not part of "This month"
func TestIgnoredSessionIsNotInThisMonth(t *testing.T) {
	e := newEnv(t)
	p, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	if _, err := e.st.CreateCard(bg, "AB12", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for i := int64(0); i < 2; i++ {
		o, _ := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "AB12", MeterStart: 1000 + i*2000, TS: e.now.Add(-time.Duration(4-2*i) * time.Hour), HasTS: true})
		_ = e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: o.ID, MeterStop: 3000 + i*2000, TS: e.now.Add(-time.Duration(3-2*i) * time.Hour), HasTS: true})
	}
	type month struct {
		Month struct {
			People []struct {
				Count    int   `json:"count"`
				EnergyWh int64 `json:"energy_wh"`
			} `json:"people"`
		} `json:"month"`
	}
	var before, after month
	e.get("/api/v1/overview", &before)
	var l sessionsResp
	e.get("/api/v1/sessions?limit=1", &l)
	var det struct {
		Version string `json:"version"`
	}
	e.get(fmt.Sprintf("/api/v1/sessions/%d", l.Items[0].ID), &det)
	if c := e.post(fmt.Sprintf("/api/v1/sessions/%d/ignore", l.Items[0].ID), map[string]string{"version": det.Version}, nil); c != 200 {
		t.Fatal(c)
	}
	e.get("/api/v1/overview", &after)
	if len(before.Month.People) == 0 || len(after.Month.People) == 0 || after.Month.People[0].Count != before.Month.People[0].Count-1 || after.Month.People[0].EnergyWh >= before.Month.People[0].EnergyWh {
		t.Fatalf("%+v %+v", before, after)
	}
}
