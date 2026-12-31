package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// what evcc's GET /api/tariff/grid answers, with a field this version does not know
const evcc = `{"rates":[
 {"start":"2026-06-01T13:00:00+02:00","end":"2026-06-01T13:15:00+02:00","value":0.175,"note":"x"},
 {"start":"2026-06-01T13:15:00+02:00","end":"2026-06-01T13:30:00+02:00","value":0.2841},
 {"start":"2026-06-01T13:30:00.250+02:00","end":"2026-06-01T14:30:00+02:00","value":-0.01}],"future":true}`

func TestPutTariffAcceptsEvccAsIs(t *testing.T) {
	e := newCurEnv(t)
	var r struct {
		OK      bool      `json:"ok"`
		Changed int       `json:"changed"`
		Until   time.Time `json:"until"`
	}
	code, b := e.do("PUT", "/api/v1/tariff", evcc)
	if code != 200 || json.Unmarshal(b, &r) != nil || !r.OK || r.Changed != 3 || !r.Until.Equal(time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC)) {
		t.Fatalf("%d %s", code, b)
	}
	// a repeat changes nothing
	if code, b = e.do("PUT", "/api/v1/tariff", evcc); code != 200 || !strings.Contains(string(b), `"changed":0`) {
		t.Fatalf("%d %s", code, b)
	}
	var g struct {
		Active  bool `json:"active"`
		Current *struct {
			Value   float64 `json:"value"`
			PriceE4 int64   `json:"price_e4"`
		} `json:"current"`
		Until *time.Time        `json:"until"`
		Rates []json.RawMessage `json:"rates"`
	}
	e.get("/api/v1/tariff", &g)
	// now is 14:00 local: the last rate applies, 13:30:00 (whole seconds) to 14:30
	if !g.Active || g.Current == nil || g.Current.PriceE4 != -100 || g.Current.Value != -0.01 || len(g.Rates) != 1 || g.Until == nil {
		t.Fatalf("%+v", g)
	}
	// the answer can be sent back as it is
	var back struct {
		Rates []json.RawMessage `json:"rates"`
	}
	e.get("/api/v1/tariff?from=2026-06-01", &back)
	if len(back.Rates) != 3 {
		t.Fatal(len(back.Rates))
	}
	raw, _ := json.Marshal(map[string]any{"rates": back.Rates})
	if code, b = e.do("PUT", "/api/v1/tariff", string(raw)); code != 200 || !strings.Contains(string(b), `"changed":0`) {
		t.Fatalf("%d %s", code, b)
	}
	var one struct {
		Rates []struct {
			Start time.Time `json:"start"`
			Value float64   `json:"value"`
		} `json:"rates"`
	}
	e.get("/api/v1/tariff?from=2026-06-01&to=2026-06-01", &one)
	if len(one.Rates) != 3 || one.Rates[1].Value != 0.2841 {
		t.Fatalf("%+v", one)
	}
	if code, b = e.do("GET", "/api/v1/tariff?from=x", nil); code != 400 {
		t.Fatalf("%d %s", code, b)
	}
}

func TestPutTariffRefusals(t *testing.T) {
	e := newCurEnv(t)
	for body, msg := range map[string]string{
		``: "Send", `{}`: "between 1 and 1000", `{"rates":[]}`: "between 1 and 1000", `[1]`: "Invalid request",
		`{"rates":[{"start":"2026-06-01T13:00:00Z","value":0.2}]}`:                                                                       "end is missing",
		`{"rates":[{"start":"2026-06-01T13:00:00Z","end":"2026-06-01T14:00:00Z"}]}`:                                                      "Rate 1: value is missing",
		`{"rates":[{"end":"2026-06-01T14:00:00Z","value":1}]}`:                                                                           "start is missing",
		`{"rates":[{"start":"yesterday","end":"2026-06-01T14:00:00Z","value":1}]}`:                                                       "RFC 3339",
		`{"rates":[{"start":"2026-06-01T13:00:00Z","end":"2026-06-01T13:00:00Z","value":1}]}`:                                            "after start",
		`{"rates":[{"start":"2026-06-01T13:00:00Z","end":"2026-08-01T13:00:00Z","value":1}]}`:                                            "31 days",
		`{"rates":[{"start":"2026-06-01T13:00:00Z","end":"2026-06-01T14:00:00Z","value":2000}]}`:                                         "between",
		`{"rates":[{"start":"2026-06-01T13:00:00Z","end":"2026-06-01T14:00:00Z","value":"1"}]}`:                                          "Invalid request",
		`{"rates":[{"start":"2026-06-01T13:00:00Z","end":"2026-06-01T14:00:00Z","value":1},{"start":"2026-06-01T13:30:00Z","value":1}]}`: "",
	} {
		code, b := e.do("PUT", "/api/v1/tariff", body)
		if (msg == "" && code != 200 && code != 400) || (msg != "" && (code != 400 || !strings.Contains(string(b), msg))) {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
	// the one that was fine did not leave rates behind that overlap
	if code, b := e.do("PUT", "/api/v1/tariff", `{"rates":[{"start":"2026-06-01T13:00:00Z","end":"2026-06-01T14:00:00Z","value":1},{"start":"2026-06-01T13:30:00Z","end":"2026-06-01T14:30:00Z","value":1}]}`); code != 400 || !strings.Contains(string(b), "overlap") {
		t.Fatalf("%d %s", code, b)
	}
	if n, _ := e.st.Changes(bg, "tariff", "", 10); len(n) > 1 {
		t.Fatalf("%+v", n)
	}
}

func TestDeleteTariffFromNow(t *testing.T) {
	e := newCurEnv(t)
	e.do("PUT", "/api/v1/tariff", evcc)
	// now is 12:00 UTC = 14:00 local: the last rate is cut there
	if code, b := e.do("DELETE", "/api/v1/tariff", nil); code != 200 || !strings.Contains(string(b), `"ok":true`) {
		t.Fatalf("%d %s", code, b)
	}
	var g struct {
		Active bool              `json:"active"`
		Rates  []json.RawMessage `json:"rates"`
		Until  *time.Time        `json:"until"`
	}
	e.get("/api/v1/tariff?from=2026-06-01", &g)
	if g.Active || len(g.Rates) != 3 || !g.Until.Equal(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", g)
	}
	if code, _ := e.do("DELETE", "/api/v1/tariff?from=2026-06-01", nil); code != 200 {
		t.Fatal(code)
	}
	e.get("/api/v1/tariff?from=2026-06-01", &g)
	if len(g.Rates) != 0 || g.Until != nil {
		t.Fatalf("%+v", g)
	}
	if code, _ := e.do("DELETE", "/api/v1/tariff?from=x", nil); code != 400 {
		t.Fatal(code)
	}
}

func TestOverviewTariffFlags(t *testing.T) {
	e := newCurEnv(t)
	var o struct {
		Warnings map[string]any `json:"warnings"`
	}
	e.get("/api/v1/overview", &o)
	if o.Warnings["default_price_missing"] != true || o.Warnings["tariff_missing"] != false {
		t.Fatalf("%v", o.Warnings)
	}
	e.do("PUT", "/api/v1/tariff", evcc) // applies now
	e.get("/api/v1/overview", &o)
	if o.Warnings["default_price_missing"] != false || o.Warnings["tariff_missing"] != false {
		t.Fatalf("%v", o.Warnings)
	}
	e.now = e.now.Add(3 * time.Hour) // the rates are over
	e.get("/api/v1/overview", &o)
	if o.Warnings["default_price_missing"] != true || o.Warnings["tariff_missing"] != true {
		t.Fatalf("%v", o.Warnings)
	}
	e.st.AddPrice(bg, "default", 0, i64(3000), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "")
	e.get("/api/v1/overview", &o)
	if o.Warnings["default_price_missing"] != false || o.Warnings["tariff_missing"] != true {
		t.Fatalf("%v", o.Warnings)
	}
}

type costsBody struct {
	Approx bool `json:"approx"`
	Items  []struct {
		EnergyWh    int64 `json:"energy_wh"`
		AmountCents int64 `json:"amount_cents"`
	} `json:"items"`
}

func TestCostsEndpoint(t *testing.T) {
	e := newCurEnv(t)
	url := "/api/v1/charge-points/WB1/costs?card_id=" + itoa(e.card.ID)
	var c costsBody
	if code := e.get(url, &c); code != 200 || c.Approx || c.Items == nil || len(c.Items) != 0 {
		t.Fatalf("%d %+v", code, c)
	}
	e.st.AddPrice(bg, "default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "")
	e.get(url, &c)
	if c.Approx || len(c.Items) != 20 || c.Items[0].EnergyWh != 5000 || c.Items[0].AmountCents != 125 {
		t.Fatalf("%+v", c)
	}
	// a dynamic price makes it a forecast
	e.do("PUT", "/api/v1/tariff", `{"rates":[{"start":"2026-06-01T12:00:00Z","end":"2026-06-02T12:00:00Z","value":0.10}]}`)
	e.get(url+"&max_current=16&ignore_schedule=true", &c)
	if !c.Approx || c.Items[0].AmountCents != 50 {
		t.Fatalf("%+v", c)
	}
	for q, want := range map[string]int{"": 400, "?card_id=x": 400, "?card_id=999": 404, "&max_current=5": 400, "&max_current=x": 400, "&max_current=99": 400, "&ignore_schedule=maybe": 400} {
		u := "/api/v1/charge-points/WB1/costs" + q
		if strings.HasPrefix(q, "&") {
			u = url + q
		}
		if code, b := e.code("GET", u, nil); code != want {
			t.Errorf("%s: %d %s", u, code, b)
		}
	}
	if code, _ := e.code("GET", "/api/v1/charge-points/NOPE/costs?card_id=1", nil); code != 404 {
		t.Fatal(code)
	}
	e.wb.noSmart = true
	if code, _ := e.code("GET", url+"&max_current=16", nil); code != 409 {
		t.Fatal(code)
	}
}

// the schedule moves the charge into the expensive night, but only on a charger that can follow it
func TestCostsWithoutSmartChargingIgnoreTheSchedule(t *testing.T) {
	e := newCurEnv(t)
	if code, b := e.code("PATCH", "/api/v1/cards/"+itoa(e.card.ID), map[string]any{"schedule": map[string]any{"from": "22:00", "to": "06:00"}}); code != 200 {
		t.Fatal(code, b)
	}
	e.do("PUT", "/api/v1/tariff", `{"rates":[{"start":"2026-06-01T10:00:00Z","end":"2026-06-01T20:00:00Z","value":0.10},{"start":"2026-06-01T20:00:00Z","end":"2026-06-02T10:00:00Z","value":0.50}]}`)
	first := func(smart bool, want int64) {
		t.Helper()
		e.wb.noSmart = !smart
		var c costsBody
		var cp struct {
			Costs *costsBody `json:"stop_after_costs"`
		}
		e.get("/api/v1/charge-points/WB1/costs?card_id="+itoa(e.card.ID), &c)
		e.get("/api/v1/charge-points/WB1", &cp)
		if cp.Costs != nil {
			c = *cp.Costs
		}
		if len(c.Items) == 0 || c.Items[0].AmountCents != want {
			t.Fatalf("smart %v: %+v", smart, c)
		}
	}
	first(true, 250)
	first(false, 50)
	e.run()
	first(true, 250)
	first(false, 50)
}

func TestStopAfterCostsOnChargers(t *testing.T) {
	e := newCurEnv(t)
	e.st.AddPrice(bg, "default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "")
	var cp struct {
		Costs *costsBody `json:"stop_after_costs"`
	}
	e.get("/api/v1/charge-points/WB1", &cp)
	if cp.Costs != nil {
		t.Fatal("no session, no costs")
	}
	e.run()
	var list []struct {
		Costs *costsBody `json:"stop_after_costs"`
	}
	e.get("/api/v1/charge-points/WB1", &cp)
	e.get("/api/v1/charge-points", &list)
	var ov struct {
		CPs []struct {
			Costs *costsBody `json:"stop_after_costs"`
		} `json:"charge_points"`
	}
	e.get("/api/v1/overview", &ov)
	for _, c := range []*costsBody{cp.Costs, list[0].Costs, ov.CPs[0].Costs} {
		if c == nil || c.Approx || len(c.Items) != 20 || c.Items[0].AmountCents != 125 {
			t.Fatalf("%+v", c)
		}
	}
}

func TestLinkStatusStopAfterCosts(t *testing.T) {
	e := newLinkEnv(t)
	status := func(q string) (v struct {
		Costs *costsBody `json:"stop_after_costs"`
	}) {
		t.Helper()
		r := e.call("GET", "/charge/status"+q, e.tok)
		if r.code != 200 {
			t.Fatal(r.code)
		}
		if err := json.Unmarshal([]byte(r.body), &v); err != nil {
			t.Fatal(err)
		}
		return
	}
	if status("").Costs != nil {
		t.Fatal("no price, no costs")
	}
	e.st.AddPrice(bg, "default", 0, i64(2500), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "")
	if c := status("").Costs; c == nil || c.Approx || len(c.Items) != 20 {
		t.Fatalf("%+v", c)
	}
	e.do("PUT", "/api/v1/tariff", `{"rates":[{"start":"2026-06-01T12:00:00Z","end":"2026-06-02T12:00:00Z","value":0.10}]}`)
	// what the page picked is used when it is allowed and ignored when it is not
	for _, q := range []string{"", "?max_current=10", "?max_current=1", "?max_current=x", "?max_current=999"} {
		if c := status(q).Costs; c == nil || !c.Approx || c.Items[0].AmountCents != 50 {
			t.Fatalf("%s: %+v", q, c)
		}
	}
	// a running charge
	if _, err := e.st.StartSession(bg, store.StartIn{CP: "SECRET-CP-ID", Connector: 1, UID: e.card.UID, MeterStart: 0, TS: e.now, HasTS: true}); err != nil {
		t.Fatal(err)
	}
	if c := status("?max_current=16").Costs; c == nil || !c.Approx || len(c.Items) != 20 {
		t.Fatalf("%+v", c)
	}
	// busy: nothing is told
	r := e.call("GET", "/charge/status", e.tok)
	if strings.Contains(r.body, "busy\":true") {
		t.Fatal(r.body)
	}
	bob, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Bob"})
	e.st.CreateCard(bg, "04D4E5F6", "Bobcard", "rfid", bob, nil, time.Time{})
	e.now = e.now.Add(time.Hour)
	e.st.StartSession(bg, store.StartIn{CP: "SECRET-CP-ID", Connector: 1, UID: "04D4E5F6", MeterStart: 100, TS: e.now, HasTS: true})
	if r = e.call("GET", "/charge/status", e.tok); !strings.Contains(r.body, `"busy":true`) || strings.Contains(r.body, "stop_after_costs") {
		t.Fatal(r.body)
	}
}

// The page behind a link tells the price before the start: the one of this card, or the current rate.
func TestLinkStatusPrice(t *testing.T) {
	e := newLinkEnv(t)
	check := func(what string, want *linkPrice) {
		t.Helper()
		var v struct{ Price *linkPrice }
		r := e.call("GET", "/charge/status", e.tok)
		if err := json.Unmarshal([]byte(r.body), &v); r.code != 200 || err != nil {
			t.Fatal(r.code, err)
		}
		if (v.Price == nil) != (want == nil) || want != nil && *v.Price != *want {
			t.Fatalf("%s: %+v, want %+v", what, v.Price, want)
		}
	}
	since := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	check("no price", nil)
	e.st.AddPrice(bg, "default", 0, i64(2500), since, "")
	check("default", &linkPrice{2500, false})
	e.do("PUT", "/api/v1/tariff", `{"rates":[{"start":"2026-06-01T12:00:00Z","end":"2026-06-01T13:00:00Z","value":0.10}]}`)
	check("current rate", &linkPrice{1000, true})
	now := e.now
	e.now = time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)
	check("after the last rate", &linkPrice{2500, false})
	e.now = now
	e.st.AddPrice(bg, "person", e.card.PersonID, i64(2000), since, "")
	check("person", &linkPrice{2000, false})
	e.st.AddPrice(bg, "card", e.card.ID, i64(1500), since, "")
	check("card", &linkPrice{1500, false})
	if _, err := e.st.StartSession(bg, store.StartIn{CP: "SECRET-CP-ID", Connector: 1, UID: e.card.UID, MeterStart: 0, TS: e.now, HasTS: true}); err != nil {
		t.Fatal(err)
	}
	check("running", nil)
	bob, _ := e.st.CreatePerson(bg, store.PersonIn{Name: "Bob"})
	e.st.CreateCard(bg, "04D4E5F6", "Bobcard", "rfid", bob, nil, time.Time{})
	e.now = e.now.Add(time.Hour)
	e.st.StartSession(bg, store.StartIn{CP: "SECRET-CP-ID", Connector: 1, UID: "04D4E5F6", MeterStart: 100, TS: e.now, HasTS: true})
	check("busy", nil)
}
