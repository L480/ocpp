package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/L480/plugkeeper/internal/store"
)

func TestChargerViewShowsMaximumStateAndOutOfService(t *testing.T) {
	e := newCurEnv(t)
	var cp struct {
		MaxCurrent      *int64 `json:"max_current"`
		MaxCurrentState string `json:"max_current_state"`
		OutOfService    bool   `json:"out_of_service"`
	}
	e.get("/api/v1/charge-points/WB1", &cp)
	if cp.MaxCurrentState != "" || cp.OutOfService {
		t.Fatalf("%+v", cp)
	}
	e.code("PATCH", "/api/v1/charge-points/WB1", `{"max_current":16}`)
	if err := e.st.SetOutOfService(bg, "WB1", true); err != nil {
		t.Fatal(err)
	}
	e.get("/api/v1/charge-points/WB1", &cp)
	if cp.MaxCurrentState != "applied" || !cp.OutOfService {
		t.Fatalf("%+v", cp)
	}
}

func TestStopAfterOfAStart(t *testing.T) {
	e := newCurEnv(t)
	if code, b := e.code("POST", "/api/v1/charge-points/WB1/start", map[string]any{"card_id": e.card.ID, "stop_after_wh": 20000}); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	if ch := e.wb.changes[0]; !ch.StopAfter.Set || *ch.StopAfter.V != 20000 || ch.Empty() {
		t.Fatalf("%+v", ch)
	}
	if code, _ := e.code("POST", "/api/v1/charge-points/WB1/start", `{"card_id":1,"stop_after_wh":"20"}`); code != 400 {
		t.Fatal(code)
	}
}

func TestStopAfterOfARunningSession(t *testing.T) {
	e := newCurEnv(t)
	id := e.run()
	url := "/api/v1/charge-points/WB1/stop-after"
	stop := func() *int64 {
		var s struct {
			Session *store.Session `json:"session"`
		}
		e.get("/api/v1/charge-points/WB1", &s)
		return s.Session.StopAfterWh
	}
	if code, b := e.code("POST", url, `{"stop_after_wh":20000}`); code != 200 || !strings.Contains(b, `"ok":true`) {
		t.Fatalf("%d %s", code, b)
	}
	if v := stop(); v == nil || *v != 20000 {
		t.Fatal(v)
	}
	var d store.SessionDetail
	e.get("/api/v1/sessions/"+itoa(id), &d)
	if d.StopAfterWh == nil || *d.StopAfterWh != 20000 {
		t.Fatal(d.StopAfterWh)
	}
	if code, _ := e.code("POST", url, `{"session_id":`+itoa(id)+`,"stop_after_wh":30000}`); code != 200 || *stop() != 30000 {
		t.Fatal(code)
	}
	// nothing is sent to the charger
	if len(e.wb.changes) != 0 {
		t.Fatalf("%+v", e.wb.changes)
	}
	for body, msg := range map[string]string{`{"stop_after_wh":99}`: "Stop after must be between 0.1 and 200 kWh", `{"stop_after_wh":200001}`: "Stop after must be between 0.1 and 200 kWh",
		`{}`: "Send stop_after_wh", `{"connector":1}`: "Send stop_after_wh", `{"stop_after_wh":"x"}`: "", `{"stop_after_wh":1.5}`: ""} {
		if code, b := e.code("POST", url, body); code != 400 || !strings.Contains(b, msg) {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
	if v := stop(); *v != 30000 {
		t.Fatalf("a refused value was stored: %d", *v)
	}
	// not above what was charged
	wh := int64(12300)
	e.st.AddMeterValues(bg, store.MeterIn{CP: "WB1", Connector: 1, TxID: id, HasTx: true, Samples: []store.Sample{{TS: e.now, HasTS: true, EnergyWh: &wh}}})
	if code, b := e.code("POST", url, `{"stop_after_wh":12300}`); code != 400 || !strings.Contains(b, "The session has already charged 12.30 kWh") {
		t.Fatalf("%d %s", code, b)
	}
	// removed
	if code, _ := e.code("POST", url, `{"stop_after_wh":null}`); code != 200 || stop() != nil {
		t.Fatal(code)
	}
	// the current command does not take it
	if code, _ := e.code("POST", "/api/v1/charge-points/WB1/current", `{"stop_after_wh":20000}`); code != 400 {
		t.Fatal(code)
	}
	if code, _ := e.code("POST", "/api/v1/charge-points/WB1/current", `{"max_current":8,"stop_after_wh":20000}`); code != 400 || len(e.wb.changes) != 0 {
		t.Fatal(code)
	}
	// audited
	l, _ := e.st.Changes(bg, "charge_point", "WB1", 30)
	found := false
	for _, c := range l {
		if c.Action == "command:stop-after" && strings.Contains(string(c.Detail), `"stop_after_wh":30000`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("%+v", l)
	}
	// a finished session keeps it in its detail
	e.code("POST", url, `{"stop_after_wh":20000}`)
	e.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: id, MeterStop: 15000, TS: e.now, HasTS: true})
	e.get("/api/v1/sessions/"+itoa(id), &d)
	if d.StopAfterWh == nil || *d.StopAfterWh != 20000 || d.State == "active" {
		t.Fatalf("%+v %s", d.StopAfterWh, d.State)
	}
	if code, _ := e.code("POST", url, `{"stop_after_wh":50000}`); code != 409 {
		t.Fatal(code)
	}
}

func TestStopAfterDoesNotChangeTheVersion(t *testing.T) {
	e := newCurEnv(t)
	id := e.run()
	var a, b store.SessionDetail
	e.get("/api/v1/sessions/"+itoa(id), &a)
	e.code("POST", "/api/v1/charge-points/WB1/stop-after", `{"stop_after_wh":20000}`)
	e.get("/api/v1/sessions/"+itoa(id), &b)
	if a.Version != b.Version {
		t.Fatal("the version changed")
	}
}

func TestCheckLimitCommand(t *testing.T) {
	e := newCurEnv(t)
	v := int64(16)
	e.wb.checked = &v
	if code, b := e.code("POST", "/api/v1/charge-points/WB1/check-limit", nil); code != 200 || !strings.Contains(b, `"limit":16`) || !strings.Contains(b, `"ok":true`) {
		t.Fatalf("%d %s", code, b)
	}
	e.wb.checked = nil
	if code, b := e.code("POST", "/api/v1/charge-points/WB1/check-limit", `{"connector":1}`); code != 200 || !strings.Contains(b, `"limit":null`) {
		t.Fatalf("%d %s", code, b)
	}
	e.wb.checkErr = store.Conflict("The charger can't report its current limit")
	if code, b := e.code("POST", "/api/v1/charge-points/WB1/check-limit", nil); code != 409 || !strings.Contains(b, "can't report") {
		t.Fatalf("%d %s", code, b)
	}
}

func TestMismatchIsShown(t *testing.T) {
	e := newCurEnv(t)
	e.run()
	if err := e.st.SetStatus(bg, "WB1", store.StatusIn{Connector: 1, Status: "Charging"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateCard(bg, e.card.ID, store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true, V: i64(10)}}); err != nil {
		t.Fatal(err)
	}
	e.wb.state, e.wb.reported = "mismatch", i64(16)
	var s struct {
		Session *struct {
			Current store.Current `json:"current"`
		} `json:"session"`
	}
	e.get("/api/v1/charge-points/WB1", &s)
	if c := s.Session.Current; c.State != "mismatch" || c.Reported == nil || *c.Reported != 16 || *c.Limit != 10 {
		t.Fatalf("%+v", c)
	}
	_, m := e.do("GET", "/metrics", nil)
	if !strings.Contains(string(m), `current_limit_applied{charge_point="WB1",connector="1"} 0`) {
		t.Errorf("a mismatch counts as applied:\n%s", m)
	}
	var raw map[string]any
	e.get("/api/v1/charge-points/WB1", &raw)
	b, _ := json.Marshal(raw)
	if !strings.Contains(string(b), `"reported":16`) {
		t.Fatal(string(b))
	}
}

func TestLinkStopAfter(t *testing.T) {
	e := newLinkEnv(t)
	post := func(path, body string) hookReply { return e.callBody("POST", path, e.tok, body) }
	e.wb.res = store.HookStarted
	if r := post("/charge/start", `{"stop_after_wh":20000}`); r.code != 200 {
		t.Fatalf("%d %s", r.code, r.body)
	}
	if ch := e.wb.changes[len(e.wb.changes)-1]; ch.StopAfter.V == nil || *ch.StopAfter.V != 20000 {
		t.Fatalf("%+v", ch)
	}
	for body, ok := range map[string]bool{`{"stop_after_wh":20000}`: true, `{"stop_after_wh":null}`: true, ``: false, `{}`: false, `{"stop_after_wh":"20"}`: false,
		`{"stop_after_wh":1.5}`: false, `{"stop_after_wh":20000,"x":1}`: false} {
		r := post("/charge/stop-after", body)
		if ok && (r.code != 200 || strings.TrimSpace(r.body) != `{"result":"changed"}`) || !ok && (r.code != 400 || strings.TrimSpace(r.body) != `{"result":"invalid"}`) {
			t.Errorf("%q: %d %s", body, r.code, r.body)
		}
	}
	// the other calls do not take it
	for _, path := range []string{"/charge/current", "/charge/stop"} {
		if r := post(path, `{"max_current":8,"stop_after_wh":20000}`); r.code != 400 {
			t.Errorf("%s: %d", path, r.code)
		}
	}
	if r := post("/charge/current", `{"stop_after_wh":20000}`); r.code != 400 {
		t.Errorf("%d", r.code)
	}
	if r := e.callBody("POST", "/charge/stop-after", "", `{"stop_after_wh":20000}`); r.code != 401 {
		t.Fatal(r.code)
	}
	// shown in the session of the status
	id := e.running(0)
	if err := e.st.SaveStopAfter(bg, id, i64(20000)); err != nil {
		t.Fatal(err)
	}
	var st struct {
		Session struct {
			StopAfterWh *int64 `json:"stop_after_wh"`
		} `json:"session"`
	}
	r := e.call("GET", "/charge/status", e.tok)
	if err := json.Unmarshal([]byte(r.body), &st); err != nil || st.Session.StopAfterWh == nil || *st.Session.StopAfterWh != 20000 {
		t.Fatalf("%s", r.body)
	}
}
