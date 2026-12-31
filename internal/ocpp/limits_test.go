package ocpp

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

func (r *curRig) setMax(v *int64) {
	r.t.Helper()
	if err := r.st.UpdateCP(bg, "WB1", store.CPPatch{MaxCurrent: store.Opt[int64]{Set: true, V: v}}); err != nil {
		r.t.Fatal(err)
	}
}

func i64(v int64) *int64 { return &v }

func (r *curRig) redial() {
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.dial()
}

func (r *curRig) defaults() (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.sets {
		if p.P.Purpose == "TxDefaultProfile" {
			n++
		}
	}
	return
}

func (r *curRig) waitDefaults(n int) {
	r.t.Helper()
	for i := 0; i < 250; i++ {
		if r.defaults() >= n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("%d default profiles, want %d", r.defaults(), n)
}

func (r *curRig) defState() string {
	c, _ := r.st.GetCP(bg, "WB1")
	return r.srv.DefaultState("WB1", c.Config, c.MaxCurrent)
}

func TestDefaultProfileSentOnConnectAndChange(t *testing.T) {
	r := newCurRig(t)
	r.setMax(i64(16))
	r.redial()
	r.waitDefaults(1)
	p := r.last()
	if p.Connector != 0 || p.P.ID != 1000 || p.P.Stack != 0 || p.P.Purpose != "TxDefaultProfile" || p.P.Kind != "Absolute" || p.P.Schedule.Unit != "A" ||
		!equal(r.limits(p), []int64{16}) || p.P.Schedule.Periods[0].Start != 0 || p.P.Schedule.Start != "2026-11-25T21:59:00Z" || p.P.Tx != 0 {
		t.Fatalf("%+v", p)
	}
	if c, _ := r.st.GetCP(bg, "WB1"); !c.DefaultSent {
		t.Fatal("not marked as sent")
	}
	r.until("the maximum is not applied", func() bool { return r.defState() == "applied" })
	sent := r.defaults() // a slow first connection may have sent one of its own
	r.sweep()
	r.sweep()
	if r.defaults() != sent {
		t.Fatalf("%d, want %d", r.defaults(), sent)
	}
	r.setMax(i64(10)) // the sweep picks up the change
	if s := r.defState(); s != "pending" {
		t.Fatal(s)
	}
	r.sweep()
	if r.defaults() != sent+1 || r.limits(r.last())[0] != 10 || r.defState() != "applied" {
		t.Fatalf("%d %+v %s", r.defaults(), r.last(), r.defState())
	}
}

func TestDefaultProfileClearedWhenTheMaximumGoes(t *testing.T) {
	r := newCurRig(t)
	r.setMax(i64(16))
	r.sweep()
	r.waitDefaults(1)
	r.setMax(nil)
	r.sweep()
	r.mu.Lock()
	clears := r.clears
	r.mu.Unlock()
	if clears != 1 {
		t.Fatalf("%d clears", clears)
	}
	if c, _ := r.st.GetCP(bg, "WB1"); c.DefaultSent {
		t.Fatal("still marked as sent")
	}
	r.sweep()
	if r.nClears() != 1 || r.defState() != "" {
		t.Fatalf("%d %q", r.nClears(), r.defState())
	}
}

func TestDefaultProfileClearedAfterARestart(t *testing.T) {
	r := newCurRig(t)
	r.setMax(i64(16))
	r.sweep()
	r.waitDefaults(1)
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.setMax(nil) // while nothing is connected: only the stored mark tells that the charger may hold one
	r.dial()
	for i := 0; i < 100 && r.nClears() < 1; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if r.nClears() != 1 {
		t.Fatalf("%d clears", r.nClears())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sets) != 1 {
		t.Fatalf("%d profiles", len(r.sets))
	}
}

func TestDefaultProfileNeedsAMaximumAndSmartCharging(t *testing.T) {
	r := newCurRig(t)
	r.sweep()
	time.Sleep(50 * time.Millisecond)
	if r.nSets() != 0 || r.nClears() != 0 {
		t.Fatal("sent without a maximum")
	}
	r.with(func() { r.profs = "Core,FirmwareManagement" })
	r.redial()
	r.waitProfiles("Core,FirmwareManagement")
	r.setMax(i64(16))
	r.sweep()
	time.Sleep(50 * time.Millisecond)
	if r.nSets() != 0 || r.defState() != "not_supported" {
		t.Fatalf("%d %s", r.nSets(), r.defState())
	}
}

func TestDefaultProfileRefusedAndNotSupported(t *testing.T) {
	r := newCurRig(t)
	r.with(func() { r.set = "Rejected" })
	r.setMax(i64(16))
	for i := 0; i < 6; i++ {
		r.sweep()
	}
	if r.nSets() != 3 || r.defState() != "rejected" {
		t.Fatalf("%d %s", r.nSets(), r.defState())
	}
	r.setMax(i64(14)) // another value is tried
	r.sweep()
	if r.nSets() != 4 {
		t.Fatalf("%d", r.nSets())
	}
	r.with(func() { r.set = "Accepted" })
	r.redial() // a new connection tries the refused value again
	r.waitSets(5)
	r.until("the maximum is not applied", func() bool { return r.defState() == "applied" })
	r.with(func() { r.set = "CALLERROR" })
	r.redial()
	r.waitSets(6)
	r.until("the maximum is not refused", func() bool { return r.defState() == "not_supported" })
	r.sweep()
	if r.nSets() != 6 || r.defState() != "not_supported" {
		t.Fatalf("%d %s", r.nSets(), r.defState())
	}
}

func TestDefaultProfileDoesNotReplaceATxProfile(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(10)})
	r.setMax(i64(16))
	id := r.startTx()
	r.waitSets(2)
	r.sweep()
	r.mu.Lock()
	defer r.mu.Unlock()
	var tx, def int
	for _, p := range r.sets {
		switch p.P.Purpose {
		case "TxProfile":
			tx++
			if p.P.ID != 1 || p.P.Tx != id {
				t.Fatalf("%+v", p)
			}
		case "TxDefaultProfile":
			def++
		}
	}
	if tx != 1 || def != 1 || r.clears != 0 {
		t.Fatalf("%d %d %d", tx, def, r.clears)
	}
}

func TestOutOfService(t *testing.T) {
	r := newCurRig(t)
	answer := "Accepted"
	var types []string
	r.with(func() {
		r.hook = func(action string, payload json.RawMessage) (any, string, bool) {
			if action != "ChangeAvailability" {
				return nil, "", false
			}
			var m struct {
				Connector int    `json:"connectorId"`
				Type      string `json:"type"`
			}
			_ = json.Unmarshal(payload, &m)
			types = append(types, fmt.Sprintf("%d%s", m.Connector, m.Type))
			return map[string]any{"status": answer}, "", true
		}
	})
	out := func() bool { c, _ := r.st.GetCP(bg, "WB1"); return c.OutOfService }
	step := func(connector int, kind, status string, want bool) {
		t.Helper()
		r.with(func() { answer = status })
		_, err := r.srv.ChangeAvailability(bg, "WB1", connector, kind)
		if status == "Rejected" && err == nil {
			t.Fatal("rejected without an error")
		}
		if out() != want {
			t.Fatalf("%d %s %s: out of service %v", connector, kind, status, out())
		}
	}
	step(0, "inoperative", "Rejected", false)
	step(1, "inoperative", "Accepted", false) // one connector is not the charger
	step(0, "inoperative", "Accepted", true)
	step(0, "operative", "Rejected", true) // refused: what was asked last stays
	step(0, "operative", "Accepted", false)
	step(0, "inoperative", "Scheduled", true)
	step(0, "operative", "Scheduled", false)
	r.mu.Lock()
	defer r.mu.Unlock()
	if fmt.Sprint(types) != "[0Inoperative 1Inoperative 0Inoperative 0Operative 0Operative 0Inoperative 0Operative]" {
		t.Fatal(types)
	}
}

func TestCompositeLimitPick(t *testing.T) {
	now := time.Date(2026, 11, 25, 23, 0, 0, 0, time.UTC)
	parse := func(s string) compositeResp {
		var r compositeResp
		if err := json.Unmarshal([]byte(s), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	periods := `"chargingSchedule":{"chargingRateUnit":"A","chargingSchedulePeriod":[{"startPeriod":0,"limit":16},{"startPeriod":"1800","limit":"10.5"}]}`
	for _, c := range []struct {
		in   string
		want float64
		nil  bool
	}{
		{`{"status":"Accepted","scheduleStart":"2026-11-25T22:50:00Z",` + periods + `}`, 16, false},
		{`{"status":"Accepted","scheduleStart":"2026-11-25T22:20:00Z",` + periods + `}`, 10.5, false},
		{`{"status":"accepted","scheduleStart":"2026-11-25T23:30:00Z",` + periods + `}`, 16, false}, // not started: the first
		{`{"status":"Accepted",` + periods + `}`, 16, false},                                        // no usable start: the first
		{`{"status":"Accepted","scheduleStart":"soon",` + periods + `}`, 16, false},
		{`{"status":"Rejected",` + periods + `}`, 0, true},
		{`{"status":"Accepted"}`, 0, true},
		{`{"status":"Accepted","chargingSchedule":{"chargingRateUnit":"A","chargingSchedulePeriod":[]}}`, 0, true},
		{`{"status":"Accepted","chargingSchedule":{"chargingRateUnit":"W","chargingSchedulePeriod":[{"startPeriod":0,"limit":3600}]}}`, 0, true},
		{`{"status":"Accepted","chargingSchedule":{"chargingRateUnit":"A","chargingSchedulePeriod":[{"startPeriod":0,"limit":"many"}]}}`, 0, true},
		{`{"status":"Accepted","chargingSchedule":{"chargingRateUnit":"A","chargingSchedulePeriod":[{"startPeriod":0,"limit":-3}]}}`, 0, true},
	} {
		got := parse(c.in).limitNow(now)
		if c.nil != (got == nil) || got != nil && *got != c.want {
			t.Errorf("%s: %v", c.in, got)
		}
	}
}

// compositeRig answers GetCompositeSchedule with the next of the given limits (the last one stays) and counts the questions.
func compositeRig(t *testing.T, answers ...any) (*curRig, func() int) {
	r := newCurRig(t)
	var mu sync.Mutex
	n := 0
	r.with(func() {
		r.hook = func(action string, _ json.RawMessage) (any, string, bool) {
			if action != "GetCompositeSchedule" {
				return nil, "", false
			}
			mu.Lock()
			defer mu.Unlock()
			a := answers[min(n, len(answers)-1)]
			n++
			if s, ok := a.(string); ok {
				return nil, s, true
			}
			return a, "", true
		}
	})
	return r, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func schedule(unit string, limit any) map[string]any {
	return map[string]any{"status": "Accepted", "connectorId": 1, "scheduleStart": "2026-11-25T22:59:00Z", "chargingSchedule": map[string]any{
		"chargingRateUnit": unit, "chargingSchedulePeriod": []any{map[string]any{"startPeriod": 0, "limit": limit}}}}
}

func TestCompositeCheck(t *testing.T) {
	check := func(name string, wantState string, wantReported *int64, wantAsked int, answers ...any) {
		t.Run(name, func(t *testing.T) {
			r, asked := compositeRig(t, answers...)
			r.patchCard(store.CardPatch{MaxCurrent: amp(10)})
			id := r.startTx()
			r.waitSets(1)
			r.sweep() // too early: the charger gets time to apply it
			if asked() != 0 {
				t.Fatal("asked at once")
			}
			for i := 0; i < 4; i++ {
				r.advance(6 * time.Second)
				r.sweep()
			}
			if st := r.srv.CurrentState("WB1", id); st != wantState {
				t.Fatalf("state %s", st)
			}
			if got := r.srv.CurrentReported("WB1", id); (got == nil) != (wantReported == nil) || got != nil && *got != *wantReported {
				t.Fatalf("reported %v", got)
			}
			if asked() != wantAsked || r.nSets() != 1 {
				t.Fatalf("asked %d times, %d profiles", asked(), r.nSets())
			}
		})
	}
	check("equal", "applied", i64(10), 1, schedule("A", 10))
	check("strings", "applied", i64(10), 1, schedule("A", "10"))
	check("lower is the charger's own", "applied", i64(6), 1, schedule("A", 6))
	check("higher twice", "mismatch", i64(16), 2, schedule("A", 16))
	check("higher once", "applied", i64(10), 2, schedule("A", 16), schedule("A", 10))
	check("within half an ampere", "applied", i64(11), 1, schedule("A", 10.5))
	check("watts", "applied", nil, 1, schedule("W", 7000))
	check("rejected", "applied", nil, 1, map[string]any{"status": "Rejected"})
	check("not implemented", "applied", nil, 1, "NotImplemented")
}

func TestCompositeCheckStartsOverWithANewProfile(t *testing.T) {
	r, asked := compositeRig(t, schedule("A", 16))
	r.patchCard(store.CardPatch{MaxCurrent: amp(10)})
	id := r.startTx()
	r.waitSets(1)
	for i := 0; i < 3; i++ {
		r.advance(6 * time.Second)
		r.sweep()
	}
	if r.srv.CurrentState("WB1", id) != "mismatch" || asked() != 2 {
		t.Fatalf("%s %d", r.srv.CurrentState("WB1", id), asked())
	}
	if _, err := r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(8)}); err != nil {
		t.Fatal(err)
	}
	if st := r.srv.CurrentState("WB1", id); st != "applied" {
		t.Fatal(st)
	}
	r.advance(6 * time.Second)
	r.sweep()
	r.sweep()
	if asked() != 4 || r.srv.CurrentState("WB1", id) != "mismatch" {
		t.Fatalf("%d %s", asked(), r.srv.CurrentState("WB1", id))
	}
}

func TestNotImplementedCompositeIsNotAskedAgain(t *testing.T) {
	r, asked := compositeRig(t, "NotImplemented")
	if _, err := r.srv.CheckLimit(bg, "WB1", 1); err != errNoReport {
		t.Fatal(err)
	}
	if _, err := r.srv.CheckLimit(bg, "WB1", 1); err != errNoReport || asked() != 1 {
		t.Fatalf("%v %d", err, asked())
	}
}

// Every question a charger leaves open takes a whole timeout, and a change of the current has to wait for it.
func TestUnreadableCompositeIsNotAskedAgain(t *testing.T) {
	r, asked := compositeRig(t, map[string]any{"status": "Accepted", "chargingSchedule": "none"})
	r.patchCard(store.CardPatch{MaxCurrent: amp(10)})
	id := r.startTx()
	r.waitSets(1)
	for i := 0; i < 4; i++ {
		r.advance(6 * time.Second)
		r.sweep()
	}
	if st := r.srv.CurrentState("WB1", id); st != "applied" || asked() != 1 {
		t.Fatalf("%s, asked %d times", st, asked())
	}
}

func TestCheckLimit(t *testing.T) {
	r, _ := compositeRig(t, schedule("A", 16), schedule("W", 3000), map[string]any{"status": "Rejected"})
	if v, err := r.srv.CheckLimit(bg, "WB1", 1); err != nil || v == nil || *v != 16 {
		t.Fatalf("%v %v", v, err)
	}
	for i := 0; i < 2; i++ {
		if v, err := r.srv.CheckLimit(bg, "WB1", 1); err != nil || v != nil {
			t.Fatalf("%v %v", v, err)
		}
	}
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	if _, err := r.srv.CheckLimit(bg, "WB1", 1); err != ErrOffline {
		t.Fatal(err)
	}
}

// stop-after

type stopRig struct {
	*curRig
	mu    sync.Mutex
	stops int
	reply string
}

func newStopRig(t *testing.T) *stopRig {
	s := &stopRig{curRig: newCurRig(t), reply: "Accepted"}
	s.with(func() {
		s.hook = func(action string, _ json.RawMessage) (any, string, bool) {
			if action != "RemoteStopTransaction" {
				return nil, "", false
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			s.stops++
			return map[string]any{"status": s.reply}, "", true
		}
	})
	return s
}

func (s *stopRig) nStops() int { s.mu.Lock(); defer s.mu.Unlock(); return s.stops }

func (s *stopRig) waitStops(n int) {
	s.t.Helper()
	for i := 0; i < 250; i++ {
		if s.nStops() >= n {
			time.Sleep(60 * time.Millisecond) // a second one would show up now
			if s.nStops() != n {
				s.t.Fatalf("%d stops, want %d", s.nStops(), n)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Fatalf("%d stops after 5 s, want %d", s.nStops(), n)
}

// reading sends the meter at the clock of the rig, one minute after the last one.
func (s *stopRig) reading(id, wh int64) {
	s.advance(time.Minute)
	s.c.mustCall("MeterValues", map[string]any{"connectorId": 1, "transactionId": id, "meterValue": []any{map[string]any{"timestamp": s.now().Format(time.RFC3339),
		"sampledValue": []any{map[string]any{"value": fmt.Sprint(wh), "unit": "Wh"}}}}})
}

func TestStopAfterByStartStopsOnceWithoutSmartCharging(t *testing.T) {
	s := newStopRig(t)
	s.with(func() { s.profs = "Core" })
	s.redial()
	s.waitProfiles("Core")
	if err := s.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{StopAfter: amp(5000)}); err != nil {
		t.Fatal(err) // no Smart Charging is needed for it
	}
	id := s.startTx()
	if x, _ := s.st.RunningSession(bg, "WB1", 1); x.StopAfterWh == nil || *x.StopAfterWh != 5000 {
		t.Fatalf("%+v", x.StopAfterWh)
	}
	s.reading(id, 4000)
	s.reading(id, 5000)
	s.waitStops(1)
	s.reading(id, 6000) // accepted: not asked again
	s.waitStops(1)
	if n := s.nSets(); n != 0 {
		t.Fatalf("%d profiles", n)
	}
	if evs, err := s.st.ListEvents(bg, "limit.reached", nil, nil, 100); err != nil || len(evs) != 0 {
		t.Fatalf("limit.reached for stop after: %v %v", evs, err)
	}
}

func TestStopAfterRetriesAfterARefusedStop(t *testing.T) {
	s := newStopRig(t)
	s.reply = "Rejected"
	id := s.startTx()
	if err := s.st.SetStopAfter(bg, "WB1", id, i64(2000)); err != nil {
		t.Fatal(err)
	}
	s.reading(id, 1500)
	s.reading(id, 2100)
	s.waitStops(1)
	s.reading(id, 2200) // one minute later: too early for another try
	s.waitStops(1)
	s.mu.Lock()
	s.reply = "Accepted"
	s.mu.Unlock()
	s.advance(2 * time.Minute)
	s.reading(id, 2300)
	s.waitStops(2)
	s.reading(id, 2400)
	s.waitStops(2)
}

func TestStopAfterChangedAndRemoved(t *testing.T) {
	s := newStopRig(t)
	id := s.startTx()
	s.reading(id, 3000)
	for _, c := range []struct {
		v    *int64
		code int
		msg  string
	}{
		{i64(3000), 400, "The session has already charged 3.00 kWh"},
		{i64(50), 400, "Stop after must be between 0.1 and 200 kWh"},
		{i64(200001), 400, "Stop after must be between 0.1 and 200 kWh"},
	} {
		err := s.st.SetStopAfter(bg, "WB1", id, c.v)
		if se, ok := err.(*store.Err); !ok || se.Code != c.code || se.Msg != c.msg {
			t.Fatalf("%v: %v", *c.v, err)
		}
	}
	if err := s.st.SetStopAfter(bg, "WB1", id, i64(4000)); err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetStopAfter(bg, "WB1", id, nil); err != nil {
		t.Fatal(err)
	}
	s.reading(id, 9000)
	time.Sleep(100 * time.Millisecond)
	if s.nStops() != 0 {
		t.Fatal("stopped without a limit")
	}
	if err := s.st.SetStopAfter(bg, "WB1", id+1, i64(20000)); err == nil {
		t.Fatal("another session")
	}
}

func TestStopAfterAndMonthlyLimit(t *testing.T) {
	s := newStopRig(t)
	lim := int64(3000)
	cards, _ := s.st.ListCards(bg, false)
	if err := s.st.UpdatePerson(bg, cards[0].PersonID, store.PersonPatch{MonthlyLimitWh: store.Opt[int64]{Set: true, V: &lim}}); err != nil {
		t.Fatal(err)
	}
	id := s.startTx()
	if err := s.st.SetStopAfter(bg, "WB1", id, i64(2000)); err != nil {
		t.Fatal(err)
	}
	s.reading(id, 2500) // stop after comes first
	s.waitStops(1)
	s.advance(2 * time.Minute)
	s.reading(id, 3500) // the monthly limit too: the stop was accepted, so nothing more is sent
	s.waitStops(1)
}

func TestStopAfterSurvivesARestartOfTheBackend(t *testing.T) {
	s := newStopRig(t)
	id := s.startTx()
	if err := s.st.SetStopAfter(bg, "WB1", id, i64(2000)); err != nil {
		t.Fatal(err)
	}
	s.redial() // nothing of it lives in the connection
	s.reading(id, 2500)
	s.waitStops(1)
}

func TestStopAfterByLink(t *testing.T) {
	s := newStopRig(t)
	cards, _ := s.st.ListCards(bg, false)
	card := cards[0]
	if res, err := s.srv.StopAfterByLink(bg, "WB1", card, store.CurrentChange{StopAfter: amp(5000)}); err != nil || res != store.LinkNotRunning {
		t.Fatalf("%q %v", res, err)
	}
	id := s.startTx()
	if res, err := s.srv.StopAfterByLink(bg, "WB1", card, store.CurrentChange{StopAfter: amp(5000)}); err != nil || res != store.LinkChanged {
		t.Fatalf("%q %v", res, err)
	}
	if x, _ := s.st.RunningSession(bg, "WB1", 1); x.ID != id || *x.StopAfterWh != 5000 {
		t.Fatalf("%+v", x)
	}
	if _, err := s.srv.StopAfterByLink(bg, "WB1", card, store.CurrentChange{StopAfter: amp(5000), Chosen: amp(8)}); err == nil {
		t.Fatal("a current through stop-after")
	}
	if _, err := s.srv.ChangeByLink(bg, "WB1", card, store.CurrentChange{Chosen: amp(8), StopAfter: amp(5000)}); err == nil {
		t.Fatal("stop after through current")
	}
	s.c.ws.CloseNow() // works offline
	s.waitOnline("WB1", false)
	if res, err := s.srv.StopAfterByLink(bg, "WB1", card, store.CurrentChange{StopAfter: store.Opt[int64]{Set: true}}); err != nil || res != store.LinkChanged {
		t.Fatalf("%q %v", res, err)
	}
	if x, _ := s.st.RunningSession(bg, "WB1", 1); x.StopAfterWh != nil {
		t.Fatal("not removed")
	}
}

func TestStopAfterOfAStartIsCheckedBeforeAnythingIsSent(t *testing.T) {
	s := newStopRig(t)
	err := s.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{StopAfter: amp(50)})
	if se, ok := err.(*store.Err); !ok || se.Code != 400 {
		t.Fatalf("%v", err)
	}
	s.curRig.mu.Lock()
	defer s.curRig.mu.Unlock()
	if s.starts != 0 {
		t.Fatal("start sent")
	}
}
