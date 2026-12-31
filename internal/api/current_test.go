package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/notify"
	"github.com/L480/plugkeeper/internal/store"
)

type curEnv struct {
	*env
	wb   *fakeWB
	card store.Card
}

// 2026-06-01 12:00 UTC is 14:00 in Berlin; Anna's card is a rfid card with a running session of 04A1B2C3 on WB1
func newCurEnv(t *testing.T) *curEnv {
	t.Helper()
	loc, _ := time.LoadLocation("Europe/Berlin")
	st, err := store.Open(t.TempDir(), loc)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	st.Now = func() time.Time { return e.now }
	wb := &fakeWB{online: map[string]bool{"WB1": true}}
	api := &Server{St: st, WB: wb, Version: "1.2.3", Notify: notify.New(st, email.Config{}, nil)}
	e.srv = httptest.NewServer(api.Handler())
	t.Cleanup(func() { e.srv.Close(); st.Close() })
	if err := st.CreateCP(bg, "WB1", "Garage"); err != nil {
		t.Fatal(err)
	}
	p, _ := st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	id, err := st.CreateCard(bg, "04A1B2C3", "Fob", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := st.GetCard(bg, id)
	return &curEnv{e, wb, c}
}

func (e *curEnv) run() int64 {
	e.t.Helper()
	o, err := e.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "04A1B2C3", MeterStart: 0, TS: e.now.Add(-time.Hour), HasTS: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return o.ID
}

func (e *curEnv) code(method, path string, body any) (int, string) {
	e.t.Helper()
	c, b := e.do(method, path, body)
	return c, string(b)
}

func TestPatchCardCurrentFields(t *testing.T) {
	e := newCurEnv(t)
	path := "/api/v1/cards/" + itoa(e.card.ID)
	var c store.Card
	body := `{"max_current":16,"default_current":10,"schedule":{"from":"22:00","to":"06:00"}}`
	if code, b := e.code("PATCH", path, body); code != 200 || json.Unmarshal([]byte(b), &c) != nil || *c.MaxCurrent != 16 || *c.DefaultCurrent != 10 || c.Schedule.From != "22:00" {
		t.Fatalf("%d %s", code, b)
	}
	var list []store.Card
	e.get("/api/v1/cards", &list)
	if len(list) != 1 || *list[0].MaxCurrent != 16 || list[0].Schedule.To != "06:00" {
		t.Fatalf("%+v", list)
	}
	for _, bad := range []string{`{"max_current":5}`, `{"max_current":81}`, `{"default_current":20}`, `{"max_current":8}`, `{"schedule":{"from":"22:00","to":"22:00"}}`,
		`{"schedule":{"from":"25:00","to":"06:00"}}`, `{"schedule":{"from":"22:00"}}`, `{"max_current":"x"}`, `{"hours":{"from":"22:00","to":"06:00"}}`} {
		if code, b := e.code("PATCH", path, bad); code != 400 {
			t.Errorf("%s: %d %s", bad, code, b)
		}
	}
	if code, b := e.code("PATCH", path, `{"max_current":null,"default_current":null,"schedule":null}`); code != 200 || !strings.Contains(b, `"max_current":null`) || !strings.Contains(b, `"schedule":null`) {
		t.Fatalf("%d %s", code, b)
	}
	// the audit entry of a patch holds what was sent
	l, _ := e.st.Changes(bg, "card", itoa(e.card.ID), 10)
	if len(l) == 0 || strings.Contains(string(l[0].Detail), "valid_until") && !strings.Contains(string(l[0].Detail), "max_current") {
		t.Fatalf("%s", l[0].Detail)
	}
}

func TestChargerMaxCurrentAndSmartCharging(t *testing.T) {
	e := newCurEnv(t)
	var cp struct {
		MaxCurrent    *int64 `json:"max_current"`
		SmartCharging bool   `json:"smart_charging"`
	}
	if code, b := e.code("PATCH", "/api/v1/charge-points/WB1", `{"max_current":16}`); code != 200 || json.Unmarshal([]byte(b), &cp) != nil || *cp.MaxCurrent != 16 || !cp.SmartCharging {
		t.Fatalf("%d %s", code, b)
	}
	if code, _ := e.code("PATCH", "/api/v1/charge-points/WB1", `{"max_current":5}`); code != 400 {
		t.Fatal(code)
	}
	e.wb.noSmart = true
	var list []struct {
		SmartCharging bool `json:"smart_charging"`
	}
	e.get("/api/v1/charge-points", &list)
	if len(list) != 1 || list[0].SmartCharging {
		t.Fatalf("%+v", list)
	}
	if code, _ := e.code("PATCH", "/api/v1/charge-points/WB1", `{"max_current":null}`); code != 200 {
		t.Fatal(code)
	}
}

func TestStartCarriesTheChoice(t *testing.T) {
	e := newCurEnv(t)
	if code, b := e.code("POST", "/api/v1/charge-points/WB1/start", map[string]any{"card_id": e.card.ID, "max_current": 10, "ignore_schedule": true}); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	ch := e.wb.changes[0]
	if !ch.Chosen.Set || *ch.Chosen.V != 10 || ch.IgnoreSchedule == nil || !*ch.IgnoreSchedule {
		t.Fatalf("%+v", ch)
	}
	e.code("POST", "/api/v1/charge-points/WB1/start", map[string]any{"card_id": e.card.ID})
	if !e.wb.changes[1].Empty() {
		t.Fatalf("%+v", e.wb.changes[1])
	}
	// the audit entry holds only what was sent
	l, _ := e.st.Changes(bg, "charge_point", "WB1", 10)
	if !strings.Contains(string(l[1].Detail), `"max_current":10`) || strings.Contains(string(l[0].Detail), "max_current") || strings.Contains(string(l[0].Detail), "ignore_schedule") {
		t.Fatalf("%s | %s", l[1].Detail, l[0].Detail)
	}
	if code, _ := e.code("POST", "/api/v1/charge-points/WB1/start", `{"card_id":1,"max_current":"ten"}`); code != 400 {
		t.Fatal(code)
	}
}

func TestChangeTheCurrentOfARunningCharge(t *testing.T) {
	e := newCurEnv(t)
	id := e.run()
	e.wb.set = store.Current{Highest: 16}
	lim := int64(8)
	e.wb.set.Limit = &lim
	var r struct {
		OK      bool          `json:"ok"`
		Current store.Current `json:"current"`
	}
	if code, b := e.code("POST", "/api/v1/charge-points/WB1/current", `{"max_current":8}`); code != 200 || json.Unmarshal([]byte(b), &r) != nil || !r.OK || *r.Current.Limit != 8 || r.Current.Highest != 16 {
		t.Fatalf("%d %s", code, b)
	}
	if ch := e.wb.changes[0]; !ch.Chosen.Set || *ch.Chosen.V != 8 || ch.IgnoreSchedule != nil {
		t.Fatalf("%+v", ch)
	}
	for body, check := range map[string]func(store.CurrentChange) bool{
		`{"max_current":null}`:                            func(c store.CurrentChange) bool { return c.Chosen.Set && c.Chosen.V == nil },
		`{"max_current":0}`:                               func(c store.CurrentChange) bool { return c.Chosen.Set && *c.Chosen.V == 0 },
		`{"ignore_schedule":true}`:                        func(c store.CurrentChange) bool { return !c.Chosen.Set && *c.IgnoreSchedule },
		`{"session_id":` + itoa(id) + `,"max_current":9}`: func(c store.CurrentChange) bool { return *c.Chosen.V == 9 },
	} {
		n := len(e.wb.changes)
		if code, b := e.code("POST", "/api/v1/charge-points/WB1/current", body); code != 200 || len(e.wb.changes) != n+1 || !check(e.wb.changes[n]) {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
	// nothing sent: no call, no audit entry
	n := len(e.wb.changes)
	for _, body := range []any{nil, `{}`, `{"connector":1}`, `{"max_current":"x"}`, `{"unknown":1}`} {
		if code, b := e.code("POST", "/api/v1/charge-points/WB1/current", body); code != 400 || len(e.wb.changes) != n {
			t.Errorf("%v: %d %s", body, code, b)
		}
	}
	// errors of the charger pass through
	e.wb.setErr = store.Conflict("The charger rejected this current")
	if code, b := e.code("POST", "/api/v1/charge-points/WB1/current", `{"max_current":7}`); code != 409 || !strings.Contains(b, "rejected") {
		t.Fatalf("%d %s", code, b)
	}
	e.wb.setErr = store.Bad("At most 16 A with this card")
	if code, _ := e.code("POST", "/api/v1/charge-points/WB1/current", `{"max_current":20}`); code != 400 {
		t.Fatal(code)
	}
	// audited like the other commands, with what was sent
	l, _ := e.st.Changes(bg, "charge_point", "WB1", 20)
	found := false
	for _, c := range l {
		if c.Action == "command:current" && strings.Contains(string(c.Detail), `"max_current":8`) {
			found = true
			if strings.Contains(string(c.Detail), "ignore_schedule") {
				t.Fatalf("%s", c.Detail)
			}
		}
	}
	if !found {
		t.Fatalf("%+v", l)
	}
	// no session
	e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: id, MeterStop: 10, TS: e.now, HasTS: true})
	if code, _ := e.code("POST", "/api/v1/charge-points/WB1/current", `{"max_current":8}`); code != 409 {
		t.Fatal(code)
	}
}

func TestRunningSessionShowsCurrentAndPhases(t *testing.T) {
	e := newCurEnv(t)
	id := e.run()
	if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true, V: i64(16)}, DefaultCurrent: store.Opt[int64]{Set: true, V: i64(10)}}); err != nil {
		t.Fatal(err)
	}
	wh, w := int64(1500), int64(6900)
	_, err := e.st.AddMeterValues(bg, store.MeterIn{CP: "WB1", Connector: 1, TxID: id, HasTx: true, Samples: []store.Sample{{TS: e.now, HasTS: true, EnergyWh: &wh, PowerW: &w,
		CurrentMA: [3]*int64{i64(10000), i64(10100), i64(9900)}, VoltageMV: [3]*int64{i64(229000), nil, i64(231000)}}}})
	if err != nil {
		t.Fatal(err)
	}
	e.wb.state = "pending"
	var cps []struct {
		Session *store.Session `json:"session"`
	}
	e.get("/api/v1/charge-points", &cps)
	x := cps[0].Session
	if x == nil || x.Current == nil || *x.Current.Limit != 10 || x.Current.Highest != 16 || *x.Current.Default != 10 || x.Current.State != "pending" || x.Current.ChangesAt != nil {
		t.Fatalf("%+v", x)
	}
	if len(x.Phases) != 3 || *x.Phases[0].CurrentMA != 10000 || x.Phases[1].VoltageMV != nil || *x.Phases[2].VoltageMV != 231000 {
		t.Fatalf("%+v", x.Phases)
	}
	var ov struct {
		CPs []struct {
			Session *store.Session `json:"session"`
		} `json:"charge_points"`
	}
	e.get("/api/v1/overview", &ov)
	if ov.CPs[0].Session.Current == nil || ov.CPs[0].Session.Current.State != "pending" {
		t.Fatal("overview")
	}
	var d struct {
		Current *store.Current `json:"current"`
		Phases  []store.Phase  `json:"phases"`
		Meter   []struct {
			CurrentMA []*int64 `json:"current_ma"`
			VoltageMV []*int64 `json:"voltage_mv"`
		} `json:"meter_values"`
	}
	e.get("/api/v1/sessions/"+itoa(id), &d)
	if d.Current == nil || len(d.Phases) != 3 || len(d.Meter) != 1 || *d.Meter[0].CurrentMA[1] != 10100 || d.Meter[0].VoltageMV[1] != nil {
		t.Fatalf("%+v", d)
	}
	// the list never carries them
	_, b := e.do("GET", "/api/v1/sessions", nil)
	if strings.Contains(string(b), `"current"`) || strings.Contains(string(b), `"phases"`) {
		t.Fatal("list carries live values")
	}
	// a finished session has phases but no current
	e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: id, MeterStop: 2000, TS: e.now, HasTS: true})
	var done struct {
		Current *store.Current `json:"current"`
		Phases  []store.Phase  `json:"phases"`
	}
	e.get("/api/v1/sessions/"+itoa(id), &done)
	if done.Current != nil || len(done.Phases) != 3 {
		t.Fatalf("%+v", done)
	}
}

func TestCurrentMetrics(t *testing.T) {
	e := newCurEnv(t)
	_, m := e.do("GET", "/metrics", nil)
	if strings.Contains(string(m), "current_limit") || strings.Contains(string(m), "phase_current") {
		t.Fatal("metrics without a session")
	}
	id := e.run()
	if err := e.st.SetStatus(bg, "WB1", store.StatusIn{Connector: 1, Status: "Charging"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true, V: i64(16)}}); err != nil {
		t.Fatal(err)
	}
	wh := int64(1500)
	e.st.AddMeterValues(bg, store.MeterIn{CP: "WB1", Connector: 1, TxID: id, HasTx: true, Samples: []store.Sample{{TS: e.now, HasTS: true, EnergyWh: &wh,
		CurrentMA: [3]*int64{i64(16100), nil, nil}, VoltageMV: [3]*int64{i64(229500), i64(230000), nil}}}})
	_, m = e.do("GET", "/metrics", nil)
	for _, want := range []string{
		`plugkeeper_session_current_limit_amperes{charge_point="WB1",connector="1"} 16`,
		`plugkeeper_session_current_limit_applied{charge_point="WB1",connector="1"} 1`,
		`plugkeeper_session_phase_current_amperes{charge_point="WB1",connector="1",phase="L1"} 16.1`,
		`plugkeeper_session_phase_voltage_volts{charge_point="WB1",connector="1",phase="L1"} 229.5`,
		`plugkeeper_session_phase_voltage_volts{charge_point="WB1",connector="1",phase="L2"} 230`,
	} {
		if !strings.Contains(string(m), want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(string(m), `phase_current_amperes{charge_point="WB1",connector="1",phase="L2"}`) {
		t.Error("a phase without a reading")
	}
	e.wb.state = "rejected"
	_, m = e.do("GET", "/metrics", nil)
	if !strings.Contains(string(m), `current_limit_applied{charge_point="WB1",connector="1"} 0`) {
		t.Error("rejected counts as applied")
	}
	// paused by the schedule: a limit of 0, not an absent one
	if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{Schedule: store.Opt[store.Schedule]{Set: true, V: &store.Schedule{From: "22:00", To: "06:00"}}}); err != nil {
		t.Fatal(err)
	}
	_, m = e.do("GET", "/metrics", nil)
	if !strings.Contains(string(m), `current_limit_amperes{charge_point="WB1",connector="1"} 0`) {
		t.Errorf("paused:\n%s", m)
	}
	// without a limit nothing is exported
	if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true}, Schedule: store.Opt[store.Schedule]{Set: true}}); err != nil {
		t.Fatal(err)
	}
	_, m = e.do("GET", "/metrics", nil)
	if strings.Contains(string(m), "plugkeeper_session_current_limit") {
		t.Error("limit without a limit")
	}
}

// link calls

func (e *linkEnv) running(maxA int64) int64 {
	e.t.Helper()
	if maxA > 0 {
		if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true, V: &maxA}}); err != nil {
			e.t.Fatal(err)
		}
	}
	o, err := e.st.StartSession(bg, store.StartIn{CP: "SECRET-CP-ID", Connector: 1, UID: e.card.UID, MeterStart: 0, TS: e.now.Add(-time.Hour), HasTS: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return o.ID
}

type linkStatus struct {
	Busy    bool           `json:"busy"`
	Current *store.Current `json:"current"`
}

func (e *linkEnv) status() (linkStatus, string) {
	r := e.call("GET", "/charge/status", e.tok)
	var s linkStatus
	_ = json.Unmarshal([]byte(r.body), &s)
	return s, r.body
}

func TestLinkStatusCurrent(t *testing.T) {
	e := newLinkEnv(t)
	// no maximum anywhere: nothing limits, up to the top
	if s, b := e.status(); s.Current == nil || s.Current.Limit != nil || s.Current.Highest != 32 || s.Current.State != "" {
		t.Fatalf("%s", b)
	}
	// what a start would get, outside the schedule
	if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true, V: i64(16)}, DefaultCurrent: store.Opt[int64]{Set: true, V: i64(10)},
		Schedule: store.Opt[store.Schedule]{Set: true, V: &store.Schedule{From: "22:00", To: "06:00"}}}); err != nil {
		t.Fatal(err)
	}
	s, b := e.status()
	if s.Current == nil || *s.Current.Limit != 0 || *s.Current.Default != 10 || s.Current.Schedule.From != "22:00" || s.Current.ChangesAt == nil || !s.Current.ChangesAt.Equal(time.Date(2026, 6, 1, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("%s", b)
	}
	// running: what the session has, with the state of the charger
	e.wb.state = "applied"
	e.running(0)
	if s, b = e.status(); s.Current == nil || *s.Current.Limit != 0 || s.Current.State != "applied" {
		t.Fatalf("%s", b)
	}
	// absent without Smart Charging
	e.wb.noSmart = true
	if s, b = e.status(); s.Current != nil || strings.Contains(b, `"current"`) {
		t.Fatalf("%s", b)
	}
}

func TestLinkStatusBusyHasNoCurrent(t *testing.T) {
	e := newLinkEnv(t)
	p, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Ben"})
	e.st.CreateCard(bg, "04D4E5F6", "Fob", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if _, err := e.st.StartSession(bg, store.StartIn{CP: "SECRET-CP-ID", Connector: 1, UID: "04D4E5F6", TS: e.now, HasTS: true}); err != nil {
		t.Fatal(err)
	}
	if s, b := e.status(); !s.Busy || strings.Contains(b, `"current"`) {
		t.Fatalf("%s", b)
	}
}

func TestLinkStartAndCurrentBodies(t *testing.T) {
	e := newLinkEnv(t)
	post := func(path, body string) hookReply { return e.callBody("POST", path, e.tok, body) }
	// start: the body is optional
	for body, ok := range map[string]bool{"": true, `{}`: true, `{"max_current":10}`: true, `{"max_current":null}`: true, `{"max_current":10,"ignore_schedule":true}`: true, `{"ignore_schedule":true}`: true,
		`{"max_current":0}`: false, `{"ignore_schedule":false}`: false, `{"max_current":"10"}`: false, `{"max_current":10,"x":1}`: false, `{"max_current":10} {}`: false,
		`[10]`: false, `null`: true, `{"max_current":10`: false, `{"max_current":1.5}`: false} {
		e.wb.res = store.HookStarted
		e.wb.calls = nil
		r := post("/charge/start", body)
		if ok && r.code != 200 || !ok && (r.code != 400 || strings.TrimSpace(r.body) != `{"result":"invalid"}` || len(e.wb.calls) != 0) {
			t.Errorf("%q: %d %s", body, r.code, r.body)
		}
	}
	e.wb.changes = nil
	post("/charge/start", `{"max_current":10,"ignore_schedule":true}`)
	if ch := e.wb.changes[0]; *ch.Chosen.V != 10 || !*ch.IgnoreSchedule {
		t.Fatalf("%+v", ch)
	}
	// more than 1 KiB
	if r := post("/charge/start", `{"max_current":10,"pad":"`+strings.Repeat("x", 2000)+`"}`); r.code != 400 {
		t.Fatalf("%d", r.code)
	}
	// stop takes no input
	if r := post("/charge/stop", `{"max_current":8}`); r.code != 400 {
		t.Fatalf("%d", r.code)
	}
	// current: a body with something to change is a must
	for body, ok := range map[string]bool{"": false, `{}`: false, `{"max_current":8}`: true, `{"max_current":null}`: true, `{"ignore_schedule":true}`: true, `{"max_current":8,"ignore_schedule":true}`: true,
		`{"max_current":0}`: false, `{"ignore_schedule":false}`: false, `{"max_current":8,"connector":1}`: false} {
		e.wb.chRes = ""
		r := post("/charge/current", body)
		if ok && (r.code != 200 || strings.TrimSpace(r.body) != `{"result":"changed"}`) || !ok && (r.code != 400 || strings.TrimSpace(r.body) != `{"result":"invalid"}`) {
			t.Errorf("%q: %d %s", body, r.code, r.body)
		}
	}
	for res, code := range map[string]int{store.LinkNotRunning: 409, store.HookRejected: 409, store.LinkWait: 429, store.HookOffline: 503, store.LinkChanged: 200} {
		e.wb.chRes = res
		if r := post("/charge/current", `{"max_current":8}`); r.code != code || strings.TrimSpace(r.body) != `{"result":"`+res+`"}` {
			t.Errorf("%s: %d %s", res, r.code, r.body)
		}
	}
	// only with the token, only a POST
	if r := e.callBody("POST", "/charge/current", "", `{"max_current":8}`); r.code != 401 {
		t.Fatal(r.code)
	}
	if r := e.callBody("GET", "/charge/current", e.tok, ""); r.code == 200 {
		t.Fatal("GET works")
	}
	// recorded in the change log like start and stop
	l, _ := e.st.Changes(bg, "card", itoa(e.card.ID), 100)
	n := 0
	for _, c := range l {
		if c.Action == "link:current" {
			n++
			if c.Actor != "charging link" {
				t.Errorf("actor %q", c.Actor)
			}
		}
	}
	if n < 2 {
		t.Errorf("%d current calls in the change log", n)
	}
}

func TestLinkCannotReachTheRestOfTheRule(t *testing.T) {
	e := newLinkEnv(t)
	for _, body := range []string{`{"max_current":8,"max":99}`, `{"default_current":8}`, `{"schedule":null}`, `{"session_id":1,"max_current":8}`} {
		if r := e.callBody("POST", "/charge/current", e.tok, body); r.code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, r.code)
		}
	}
	if len(e.wb.changes) != 0 {
		t.Fatal("sent")
	}
}

func TestScheduleDaysThroughTheAPI(t *testing.T) {
	e := newCurEnv(t)
	path := "/api/v1/cards/" + itoa(e.card.ID)
	var c store.Card
	if code, b := e.code("PATCH", path, `{"schedule":{"from":"22:00","to":"06:00","days":["sun","fri","mon"]}}`); code != 200 || json.Unmarshal([]byte(b), &c) != nil || strings.Join(c.Schedule.Days, ",") != "mon,fri,sun" {
		t.Fatal(code, b)
	}
	for _, bad := range []string{`"days":[]`, `"days":["mon","mon"]`, `"days":["monday"]`, `"days":["Mon"]`, `"days":"mon"`, `"days":[1]`} {
		if code, b := e.code("PATCH", path, `{"schedule":{"from":"22:00","to":"06:00",`+bad+`}}`); code != 400 {
			t.Errorf("%s: %d %s", bad, code, b)
		}
	}
	if code, b := e.code("PATCH", path, `{"schedule":{"from":"22:00","to":"06:00","days":["mon","tue","wed","thu","fri","sat","sun"]}}`); code != 200 || strings.Contains(b, `"days"`) {
		t.Fatal(code, b)
	}
	if code, b := e.code("PATCH", path, `{"schedule":{"from":"22:00","to":"06:00"}}`); code != 200 || strings.Contains(b, `"days"`) {
		t.Fatal(code, b)
	}
}
