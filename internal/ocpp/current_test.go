package ocpp

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

type profile struct {
	Connector int `json:"connectorId"`
	P         struct {
		ID       int    `json:"chargingProfileId"`
		Tx       int64  `json:"transactionId"`
		Stack    int    `json:"stackLevel"`
		Purpose  string `json:"chargingProfilePurpose"`
		Kind     string `json:"chargingProfileKind"`
		Schedule struct {
			Start   string `json:"startSchedule"`
			Unit    string `json:"chargingRateUnit"`
			Periods []struct {
				Start int   `json:"startPeriod"`
				Limit int64 `json:"limit"`
			} `json:"chargingSchedulePeriod"`
		} `json:"chargingSchedule"`
	} `json:"csChargingProfiles"`
}

type curRig struct {
	*harness
	c       *client
	clk     atomic.Int64 // the clock of the backend, in ns
	mu      sync.Mutex
	sets    []profile
	clears  int
	set     string // answer to SetChargingProfile: Accepted, Rejected, NotSupported or CALLERROR
	clear   string
	multiNo bool // refuse profiles with several periods
	profs   string
	starts  int
	changes []string
	sampled string // answer to ChangeConfiguration of MeterValuesSampledData
	card    int64
	hook    func(action string, payload json.RawMessage) (any, string, bool) // answers before the rig does
}

// the backend's clock is Wednesday 2026-11-25 23:00 in Berlin: inside the schedule 22:00 to 06:00
func newCurRig(t *testing.T) *curRig {
	h := newHarness(t)
	h.srv.CallTimeout = time.Second
	r := &curRig{harness: h, set: "Accepted", clear: "Accepted", profs: "Core,SmartCharging", sampled: "Accepted"}
	r.clk.Store(time.Date(2026, 11, 25, 23, 0, 0, 0, berlin).UnixNano())
	r.st.Now = func() time.Time { return time.Unix(0, r.clk.Load()).UTC() }
	r.person("Anna", "04A1B2C3")
	cards, _ := r.st.ListCards(bg, false)
	r.card = cards[0].ID
	r.dial()
	r.waitProfiles(r.profs) // before that, a profile has 3 periods at most
	return r
}

var berlin, _ = time.LoadLocation("Europe/Berlin")

func (r *curRig) now() time.Time { return r.st.Now() }

func (r *curRig) advance(d time.Duration) { r.clk.Add(int64(d)) }

func (r *curRig) dial() {
	r.c = r.connect("/WB1")
	r.waitOnline("WB1", true)
	r.c.onCall = func(action string, payload json.RawMessage) (any, string) {
		r.mu.Lock()
		h := r.hook
		r.mu.Unlock()
		if h != nil {
			if v, code, ok := h(action, payload); ok {
				return v, code
			}
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		switch action {
		case "GetConfiguration":
			return map[string]any{"configurationKey": []any{
				map[string]any{"key": "SupportedFeatureProfiles", "value": r.profs, "readonly": true},
				map[string]any{"key": "ChargeProfileMaxStackLevel", "value": "3", "readonly": true},
				map[string]any{"key": "ChargingScheduleMaxPeriods", "value": "5", "readonly": true},
				map[string]any{"key": "MeterValuesSampledData", "value": "Energy.Active.Import.Register"},
			}}, ""
		case "SetChargingProfile":
			var p profile
			_ = json.Unmarshal(payload, &p)
			r.sets = append(r.sets, p)
			switch {
			case r.set == "CALLERROR":
				return nil, "NotImplemented"
			case r.multiNo && len(p.P.Schedule.Periods) > 1:
				return map[string]any{"status": "Rejected"}, ""
			}
			return map[string]any{"status": r.set}, ""
		case "ClearChargingProfile":
			r.clears++
			return map[string]any{"status": r.clear}, ""
		case "RemoteStartTransaction":
			r.starts++
			return map[string]any{"status": "Accepted"}, ""
		case "ChangeConfiguration":
			var m map[string]string
			_ = json.Unmarshal(payload, &m)
			r.changes = append(r.changes, m["key"]+"="+m["value"])
			if m["key"] == "MeterValuesSampledData" && strings.Contains(m["value"], "Current.Import") {
				return map[string]any{"status": r.sampled}, ""
			}
			return map[string]any{"status": "Accepted"}, ""
		}
		return map[string]any{"status": "Accepted"}, ""
	}
	r.c.mustCall("BootNotification", map[string]any{"chargePointVendor": "Acme", "chargePointModel": "X1"})
}

func (r *curRig) patchCard(p store.CardPatch) {
	r.t.Helper()
	if err := r.st.UpdateCard(bg, r.card, p); err != nil {
		r.t.Fatal(err)
	}
}

func amp(v int64) store.Opt[int64] { return store.Opt[int64]{Set: true, V: &v} }

func (r *curRig) startTx() int64 {
	r.t.Helper()
	m := r.c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "04A1B2C3", "meterStart": 0, "timestamp": r.now().Format(time.RFC3339)})
	return int64(m["transactionId"].(float64))
}

// waitProfiles waits until the configuration of the new connection is stored
func (r *curRig) waitProfiles(want string) {
	r.t.Helper()
	for i := 0; i < 250; i++ {
		c, _ := r.st.GetCP(bg, "WB1")
		for _, k := range c.Config {
			if k.Key == "SupportedFeatureProfiles" && k.Value == want {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatal("configuration never arrived")
}

func (r *curRig) with(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

func (r *curRig) nClears() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clears
}

func (r *curRig) nSets() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sets)
}

func (r *curRig) last() profile {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sets[len(r.sets)-1]
}

func (r *curRig) waitSets(n int) {
	r.t.Helper()
	for i := 0; i < 250; i++ {
		if r.nSets() >= n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("%d profiles after 5 s, want %d", r.nSets(), n)
}

// until waits for something that happens after the charger's answer; a slow disk can take a while to store it
func (r *curRig) until(what string, ok func() bool) {
	r.t.Helper()
	for i := 0; i < 250; i++ {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatal(what)
}

// settle waits until what a sweep triggered is over
func (r *curRig) sweep() {
	r.srv.conn("WB1").reconcile(true)
}

func (r *curRig) limits(p profile) []int64 {
	var o []int64
	for _, x := range p.P.Schedule.Periods {
		o = append(o, x.Limit)
	}
	return o
}

func equal(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestProfileAfterStartTransactionAnswer(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16), DefaultCurrent: amp(10),
		Schedule: store.Opt[store.Schedule]{Set: true, V: &store.Schedule{From: "22:00", To: "06:00"}}})
	id := r.startTx()
	r.waitSets(1)
	p := r.last()
	if p.Connector != 1 || p.P.ID != 1 || p.P.Tx != id || p.P.Stack != 3 || p.P.Purpose != "TxProfile" || p.P.Kind != "Absolute" || p.P.Schedule.Unit != "A" {
		t.Fatalf("%+v", p)
	}
	ps := p.P.Schedule.Periods
	// 23:00 inside: 10 A, 0 A from 06:00 (7 h 1 min after the start of the schedule one minute back), 10 A from 22:00
	if !equal(r.limits(p), []int64{10, 0, 10, 0, 10}) || ps[0].Start != 0 || ps[1].Start != 7*3600+60 || ps[2].Start != 23*3600+60 {
		t.Fatalf("%+v", ps)
	}
	if p.P.Schedule.Start != "2026-11-25T21:59:00Z" {
		t.Fatal(p.P.Schedule.Start)
	}
	// the answer to StartTransaction went out before the profile
	posStart, posSet := -1, -1
	r.until("both messages are not in the log", func() bool {
		lg, _ := r.st.Log(bg, "WB1", "", 100)
		posStart, posSet = -1, -1
		for i, e := range lg { // newest first
			if e.Dir == "out" && e.Action == "StartTransaction" {
				posStart = i
			}
			if e.Dir == "out" && e.Action == "SetChargingProfile" {
				posSet = i
			}
		}
		return posStart >= 0 && posSet >= 0
	})
	if posSet > posStart {
		t.Fatalf("order: answer at %d, profile at %d (newest first)", posStart, posSet)
	}
	r.until("the profile is not applied", func() bool { return r.srv.CurrentState("WB1", id) == "applied" })
	r.sweep() // nothing changed: nothing is sent
	if r.nSets() != 1 {
		t.Fatalf("%d profiles", r.nSets())
	}
}

func TestNothingIsSentWithoutALimit(t *testing.T) {
	r := newCurRig(t)
	id := r.startTx()
	r.sweep()
	time.Sleep(100 * time.Millisecond)
	if r.nSets() != 0 || r.nClears() != 0 {
		t.Fatal("something was sent")
	}
	if j, _ := r.st.CurrentJob(bg, id); j.Sent {
		t.Fatal("sent")
	}
}

func TestProfileSentAgainAfterReconnect(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	r.startTx()
	r.waitSets(1)
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.dial()
	r.waitSets(2)
	if p := r.last(); !equal(r.limits(p), []int64{16}) {
		t.Fatalf("%+v", p)
	}
}

func TestProfileSentAgainAtEveryBoundary(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{DefaultCurrent: amp(10), Schedule: store.Opt[store.Schedule]{Set: true, V: &store.Schedule{From: "22:00", To: "06:00"}}})
	r.startTx()
	r.waitSets(1)
	r.advance(5 * time.Hour) // 04:00, the same profile
	r.sweep()
	if r.nSets() != 1 {
		t.Fatalf("%d", r.nSets())
	}
	r.advance(2*time.Hour + 30*time.Second) // 06:00:30: paused, the first period is gone
	r.sweep()
	if r.nSets() != 2 || !equal(r.limits(r.last()), []int64{0, 10, 0, 10, 0}) {
		t.Fatalf("%d %+v", r.nSets(), r.last())
	}
	r.advance(16 * time.Hour) // 22:00:30
	r.sweep()
	if r.nSets() != 3 || r.limits(r.last())[0] != 10 {
		t.Fatalf("%d %+v", r.nSets(), r.last())
	}
}

func TestLimitRemovedClearsTheProfile(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	id := r.startTx()
	r.waitSets(1)
	if j, _ := r.st.CurrentJob(bg, id); !j.Sent {
		t.Fatal("not marked as sent")
	}
	r.patchCard(store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true}})
	r.sweep()
	if r.nClears() != 1 {
		t.Fatalf("%d clears", r.nClears())
	}
	if j, _ := r.st.CurrentJob(bg, id); j.Sent {
		t.Fatal("still marked as sent")
	}
	r.sweep()
	if r.nClears() != 1 {
		t.Fatal("cleared twice")
	}
	// Unknown clears the mark as well, also after a restart of the connection (nothing is known in memory)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	r.sweep()
	r.with(func() { r.clear = "Unknown" })
	r.patchCard(store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true}})
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.dial()
	for i := 0; i < 100 && r.nClears() < 2; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if r.nClears() != 2 {
		t.Fatalf("%d clears", r.nClears())
	}
	r.until("Unknown must clear the mark", func() bool { j, _ := r.st.CurrentJob(bg, id); return !j.Sent })
}

func TestSeveralPeriodsRefusedThenOne(t *testing.T) {
	r := newCurRig(t)
	r.with(func() { r.multiNo = true })
	r.patchCard(store.CardPatch{DefaultCurrent: amp(10), Schedule: store.Opt[store.Schedule]{Set: true, V: &store.Schedule{From: "22:00", To: "06:00"}}})
	id := r.startTx()
	r.waitSets(2)
	r.mu.Lock()
	first, second := len(r.sets[0].P.Schedule.Periods), len(r.sets[1].P.Schedule.Periods)
	r.mu.Unlock()
	if first != 5 || second != 1 {
		t.Fatal(first, second)
	}
	r.until("not applied", func() bool { return r.srv.CurrentState("WB1", id) == "applied" })
	r.sweep()
	if r.nSets() != 2 {
		t.Fatalf("%d", r.nSets())
	}
	r.advance(8 * time.Hour) // after the boundary: one period from now on
	r.sweep()
	if r.nSets() != 3 || len(r.last().P.Schedule.Periods) != 1 || r.limits(r.last())[0] != 0 {
		t.Fatalf("%d %+v", r.nSets(), r.last())
	}
}

func TestRejectedThreeTimesThenWaits(t *testing.T) {
	r := newCurRig(t)
	r.with(func() { r.set = "Rejected" })
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	id := r.startTx()
	r.waitSets(1)
	for i := 0; i < 6; i++ {
		r.sweep()
	}
	if r.nSets() != 3 {
		t.Fatalf("%d attempts", r.nSets())
	}
	if st := r.srv.CurrentState("WB1", id); st != "rejected" {
		t.Fatal(st)
	}
	// a new connection tries again
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.with(func() { r.set = "Accepted" })
	r.dial()
	r.waitSets(4)
}

func TestNotSupported(t *testing.T) {
	r := newCurRig(t)
	r.with(func() { r.profs = "Core,FirmwareManagement,LocalAuthListManagement" })
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.dial()
	r.waitProfiles("Core,FirmwareManagement,LocalAuthListManagement")
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	id := r.startTx()
	r.sweep()
	time.Sleep(50 * time.Millisecond)
	if r.nSets() != 0 {
		t.Fatal("sent to a charger without Smart Charging")
	}
	if st := r.srv.CurrentState("WB1", id); st != "not_supported" {
		t.Fatal(st)
	}
	c, _ := r.st.GetCP(bg, "WB1")
	if r.srv.SmartCharging("WB1", c.Config) {
		t.Fatal("smart charging reported")
	}
	_, err := r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(8)})
	if se, ok := err.(*store.Err); !ok || se.Code != 409 || se.Msg != "The charger does not support a current limit" {
		t.Fatalf("%v", err)
	}
}

func TestNotImplementedAnswerIsRememberedUntilReconnect(t *testing.T) {
	r := newCurRig(t)
	r.with(func() { r.set = "CALLERROR" })
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	id := r.startTx()
	r.waitSets(1)
	time.Sleep(50 * time.Millisecond)
	r.sweep()
	r.sweep()
	if r.nSets() != 1 {
		t.Fatalf("%d", r.nSets())
	}
	if st := r.srv.CurrentState("WB1", id); st != "not_supported" {
		t.Fatal(st)
	}
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.dial()
	r.waitSets(2)
}

func TestStartWithChoice(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	if err := r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{Chosen: amp(8)}); err != nil {
		t.Fatal(err)
	}
	id := r.startTx()
	j, _ := r.st.CurrentJob(bg, id)
	if j.Rule.Chosen == nil || *j.Rule.Chosen != 8 {
		t.Fatalf("%+v", j.Rule)
	}
	r.waitSets(1)
	if r.limits(r.last())[0] != 8 {
		t.Fatalf("%+v", r.last())
	}
	// used up: a second session gets nothing of it
	if _, err := r.c.call("StopTransaction", map[string]any{"transactionId": id, "meterStop": 10, "timestamp": r.now().Format(time.RFC3339)}); false {
		t.Fatal(err)
	}
	r.advance(time.Minute)
	id2 := r.startTx()
	if j, _ = r.st.CurrentJob(bg, id2); j.Rule.Chosen != nil {
		t.Fatalf("%+v", j.Rule)
	}
}

func TestStartChoiceExpiresAndBelongsToItsCard(t *testing.T) {
	r := newCurRig(t)
	r.person("Ben", "04D4E5F6")
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	k := connKey{"WB1", 1}
	// another card starts: nothing is adopted, and the choice is gone
	if err := r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{Chosen: amp(8)}); err != nil {
		t.Fatal(err)
	}
	m := r.c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "04D4E5F6", "meterStart": 0, "timestamp": r.now().Format(time.RFC3339)})
	if j, _ := r.st.CurrentJob(bg, int64(m["transactionId"].(float64))); j.Rule.Chosen != nil {
		t.Fatal("adopted by another card")
	}
	r.srv.mu.Lock()
	left := r.srv.pending[k]
	r.srv.mu.Unlock()
	if left != nil {
		t.Fatal("not used up")
	}
	// expired
	if err := r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{Chosen: amp(8)}); err != nil {
		t.Fatal(err)
	}
	r.srv.mu.Lock()
	r.srv.pending[k].expires = time.Now().Add(-time.Second)
	r.srv.mu.Unlock()
	id := r.startTx()
	if j, _ := r.st.CurrentJob(bg, id); j.Rule.Chosen != nil {
		t.Fatal("adopted after it expired")
	}
	// the hold is the ConnectionTimeOut plus 30 s
	if err := r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{Chosen: amp(8)}); err != nil {
		t.Fatal(err)
	}
	r.srv.mu.Lock()
	d := time.Until(r.srv.pending[k].expires)
	r.srv.mu.Unlock()
	if d < 80*time.Second || d > 95*time.Second {
		t.Fatal(d) // no ConnectionTimeOut reported: 60 s
	}
	// a start without a choice replaces it
	if err := r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{}); err != nil {
		t.Fatal(err)
	}
	r.srv.mu.Lock()
	left = r.srv.pending[k]
	r.srv.mu.Unlock()
	if left != nil {
		t.Fatal("not replaced")
	}
}

func TestStartRefusedDropsTheChoice(t *testing.T) {
	r := newCurRig(t)
	r.with(func() {
		r.hook = func(string, json.RawMessage) (any, string, bool) {
			return map[string]any{"status": "Rejected"}, "", true
		}
	})
	if err := r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{Chosen: amp(8)}); err == nil {
		t.Fatal("rejected start accepted")
	}
	r.srv.mu.Lock()
	n := len(r.srv.pending)
	r.srv.mu.Unlock()
	if n != 0 {
		t.Fatal("kept")
	}
}

func TestStartChoiceValidated(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	err := r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{Chosen: amp(20)})
	if se, ok := err.(*store.Err); !ok || se.Code != 400 || se.Msg != "At most 16 A with this card" {
		t.Fatalf("%v", err)
	}
	r.mu.Lock()
	n := r.starts
	r.mu.Unlock()
	if n != 0 {
		t.Fatal("start sent")
	}
	r.with(func() { r.profs = "Core" })
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.dial()
	r.waitProfiles("Core")
	err = r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{Chosen: amp(8)})
	if se, ok := err.(*store.Err); !ok || se.Code != 409 {
		t.Fatalf("%v", err)
	}
	tr := true // the schedule alone is no limit
	if err := r.srv.RemoteStart(bg, "WB1", 1, "04A1B2C3", store.CurrentChange{IgnoreSchedule: &tr}); err != nil {
		t.Fatal(err)
	}
}

func TestSetCurrent(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16), DefaultCurrent: amp(10)})
	id := r.startTx()
	r.waitSets(1)
	time.Sleep(50 * time.Millisecond)
	cur, err := r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(8)})
	if err != nil || cur.Limit == nil || *cur.Limit != 8 || cur.State != "applied" || *cur.Chosen != 8 {
		t.Fatalf("%+v %v", cur, err)
	}
	if r.nSets() != 2 || r.limits(r.last())[0] != 8 {
		t.Fatalf("%d", r.nSets())
	}
	if j, _ := r.st.CurrentJob(bg, id); *j.Rule.Chosen != 8 {
		t.Fatal("not stored")
	}
	// the same content: stored without a message
	if _, err := r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(8)}); err != nil || r.nSets() != 2 {
		t.Fatalf("%v %d", err, r.nSets())
	}
	// pause
	if cur, err = r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(0)}); err != nil || *cur.Limit != 0 || r.limits(r.last())[0] != 0 {
		t.Fatalf("%+v %v", cur, err)
	}
	// back to the default
	if cur, err = r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: store.Opt[int64]{Set: true}}); err != nil || *cur.Limit != 10 || cur.Chosen != nil {
		t.Fatalf("%+v %v", cur, err)
	}
	// a refused change leaves the old state
	r.with(func() { r.set = "Rejected" })
	_, err = r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(7)})
	if se, ok := err.(*store.Err); !ok || se.Code != 409 || se.Msg != "The charger rejected this current" {
		t.Fatalf("%v", err)
	}
	if j, _ := r.st.CurrentJob(bg, id); j.Rule.Chosen != nil {
		t.Fatalf("stored %v", *j.Rule.Chosen)
	}
	r.with(func() { r.set = "Accepted" })
	// validation
	_, err = r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(17)})
	if se, ok := err.(*store.Err); !ok || se.Code != 400 || se.Msg != "At most 16 A with this card" {
		t.Fatalf("%v", err)
	}
	// not running on this charger / ended / offline
	if _, err = r.srv.SetCurrent(bg, "OTHER", id, store.CurrentChange{Chosen: amp(8)}); err == nil || err.(*store.Err).Code != 409 {
		t.Fatalf("%v", err)
	}
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	if _, err = r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(8)}); err != ErrOffline {
		t.Fatalf("%v", err)
	}
}

func TestSetCurrentTimeoutKeepsTheOldState(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	id := r.startTx()
	r.waitSets(1)
	time.Sleep(50 * time.Millisecond)
	r.with(func() {
		r.hook = func(a string, _ json.RawMessage) (any, string, bool) {
			if a == "SetChargingProfile" {
				time.Sleep(1500 * time.Millisecond)
			}
			return nil, "", false
		}
	})
	if _, err := r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(8)}); err != ErrTimeout {
		t.Fatalf("%v", err)
	}
	if j, _ := r.st.CurrentJob(bg, id); j.Rule.Chosen != nil {
		t.Fatal("stored")
	}
	// the charger may have taken it, so the sweep sends the stored choice again
	r.with(func() { r.hook = nil })
	r.sweep()
	if r.nSets() != 3 || r.limits(r.last())[0] != 16 { // the start, the change without an answer, the stored choice
		t.Fatalf("%d: %+v", r.nSets(), r.last())
	}
}

func TestClearRefusedIsNotRepeatedForever(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	r.startTx()
	r.waitSets(1)
	r.with(func() { r.clear = "Rejected" })
	r.patchCard(store.CardPatch{MaxCurrent: store.Opt[int64]{Set: true}})
	for range 5 {
		r.sweep()
	}
	if r.nClears() != 3 {
		t.Fatalf("%d clears", r.nClears())
	}
}

func TestSetCurrentWithoutAnyLimitClears(t *testing.T) {
	r := newCurRig(t)
	id := r.startTx()
	cur, err := r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: amp(8)})
	if err != nil || *cur.Limit != 8 {
		t.Fatalf("%+v %v", cur, err)
	}
	cur, err = r.srv.SetCurrent(bg, "WB1", id, store.CurrentChange{Chosen: store.Opt[int64]{Set: true}})
	if err != nil || cur.Limit != nil || cur.State != "" || r.nClears() != 1 {
		t.Fatalf("%+v %v %d", cur, err, r.nClears())
	}
}

func TestChangeByLinkAndStartByLink(t *testing.T) {
	r := newCurRig(t)
	r.srv.LinkHold, r.srv.LinkPause = time.Nanosecond, time.Nanosecond
	r.patchCard(store.CardPatch{MaxCurrent: amp(16)})
	cards, _ := r.st.ListCards(bg, false)
	card := cards[0]
	if res, err := r.srv.ChangeByLink(bg, "WB1", card, store.CurrentChange{Chosen: amp(8)}); err != nil || res != store.LinkNotRunning {
		t.Fatalf("%q %v", res, err)
	}
	if res, err := r.srv.StartByLink(bg, "WB1", card, store.CurrentChange{Chosen: amp(8)}); err != nil || res != store.HookStarted {
		t.Fatalf("%q %v", res, err)
	}
	id := r.startTx()
	r.waitSets(1)
	if r.limits(r.last())[0] != 8 {
		t.Fatalf("%+v", r.last())
	}
	time.Sleep(50 * time.Millisecond)
	if res, err := r.srv.ChangeByLink(bg, "WB1", card, store.CurrentChange{Chosen: amp(12)}); err != nil || res != store.LinkChanged {
		t.Fatalf("%q %v", res, err)
	}
	if j, _ := r.st.CurrentJob(bg, id); *j.Rule.Chosen != 12 {
		t.Fatal("not stored")
	}
	if _, err := r.srv.ChangeByLink(bg, "WB1", card, store.CurrentChange{Chosen: amp(20)}); err == nil || err.(*store.Err).Code != 400 {
		t.Fatalf("%v", err)
	}
	r.with(func() { r.set = "Rejected" })
	if res, err := r.srv.ChangeByLink(bg, "WB1", card, store.CurrentChange{Chosen: amp(9)}); err != nil || res != store.HookRejected {
		t.Fatalf("%q %v", res, err)
	}
}

func TestApplyRecommendedFallsBackWithoutPhases(t *testing.T) {
	r := newCurRig(t)
	r.with(func() { r.sampled = "Rejected" })
	res, err := r.srv.ApplyRecommended(bg, "WB1")
	if err != nil {
		t.Fatal(err)
	}
	var got *KeyResult
	for i := range res {
		if res[i].Key == "MeterValuesSampledData" {
			got = &res[i]
		}
	}
	if got == nil || got.Value != "Energy.Active.Import.Register,Power.Active.Import" || got.Status != "Accepted" {
		t.Fatalf("%+v", res)
	}
	var tried []string
	r.mu.Lock()
	for _, c := range r.changes {
		if strings.HasPrefix(c, "MeterValuesSampledData=") {
			tried = append(tried, c)
		}
	}
	r.mu.Unlock()
	if len(tried) != 2 || !strings.HasSuffix(tried[0], "Current.Import,Voltage") {
		t.Fatalf("%v", tried)
	}
	// both refused: the result of the second one is reported
	r.mu.Lock()
	r.changes = nil
	r.mu.Unlock()
	r.with(func() {
		r.hook = func(a string, _ json.RawMessage) (any, string, bool) {
			return map[string]any{"status": "Rejected"}, "", a == "ChangeConfiguration"
		}
	})
	res, err = r.srv.ApplyRecommended(bg, "WB1")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range res {
		if k.Key == "MeterValuesSampledData" && (k.Status != "Rejected" || k.Value != sampledNoPhases) {
			t.Fatalf("%+v", k)
		}
	}
}

func TestSamplesPhases(t *testing.T) {
	mv := func(vs ...sampledValue) []meterValue {
		return []meterValue{{Timestamp: ftime{T: time.Unix(1000, 0), OK: true}, Sampled: vs}}
	}
	sv := func(meas, phase, unit, v string) sampledValue {
		return sampledValue{Value: fstr(v), Measurand: fstr(meas), Phase: fstr(phase), Unit: fstr(unit)}
	}
	got := samples(mv(sv("Energy.Active.Import.Register", "", "Wh", "100"),
		sv("Current.Import", "L1", "A", "16.1"), sv("Current.Import", "L2", "A", "16.2"), sv("Current.Import", "L3-N", "A", "0"),
		sv("Voltage", "L1-N", "V", "229.4"), sv("Voltage", "L2", "V", "230"),
		sv("Current.Import", "", "A", "48"), sv("Voltage", "L1-L2", "V", "398"), sv("Current.Import", "L1", "A", "-3"), sv("Voltage", "L3", "V", "900000")))
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	s := got[0]
	if s.CurrentMA[0] == nil || *s.CurrentMA[0] != 16100 || *s.CurrentMA[1] != 16200 || *s.CurrentMA[2] != 0 {
		t.Fatalf("%+v", s.CurrentMA)
	}
	if *s.VoltageMV[0] != 229400 || *s.VoltageMV[1] != 230000 || s.VoltageMV[2] != nil {
		t.Fatalf("%+v", s.VoltageMV)
	}
	// a reading with phases only is kept, one with nothing usable is not
	if got = samples(mv(sv("Current.Import", "L1", "A", "5"))); len(got) != 1 || got[0].EnergyWh != nil {
		t.Fatalf("%+v", got)
	}
	if got = samples(mv(sv("Current.Import", "", "A", "5"), sv("Voltage", "L1-L2", "V", "400"))); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestPhasesReachTheSession(t *testing.T) {
	r := newCurRig(t)
	id := r.startTx()
	ts := r.now().Add(time.Minute)
	r.advance(2 * time.Minute)
	r.c.mustCall("MeterValues", map[string]any{"connectorId": 1, "transactionId": id, "meterValue": []any{map[string]any{"timestamp": ts.Format(time.RFC3339),
		"sampledValue": []any{
			map[string]any{"value": "1500", "unit": "Wh"},
			map[string]any{"value": "16.1", "measurand": "Current.Import", "phase": "L1", "unit": "A"},
			map[string]any{"value": "229.5", "measurand": "Voltage", "phase": "L1-N", "unit": "V"}}}}})
	x, _ := r.st.SessionDetail(bg, id)
	if len(x.Meter) != 1 || x.Meter[0].EnergyWh != 1500 || *x.Meter[0].CurrentMA[0] != 16100 || *x.Meter[0].VoltageMV[0] != 229500 {
		t.Fatalf("%+v", x.Meter)
	}
	if len(x.Phases) != 1 || x.Phases[0].Phase != "L1" {
		t.Fatalf("%+v", x.Phases)
	}
}

// Wednesday night is open, Thursday night is not: the profile jumps to Friday
func TestProfileFollowsTheDaysOfTheSchedule(t *testing.T) {
	r := newCurRig(t)
	r.patchCard(store.CardPatch{MaxCurrent: amp(16), DefaultCurrent: amp(10),
		Schedule: store.Opt[store.Schedule]{Set: true, V: &store.Schedule{From: "22:00", To: "06:00", Days: []string{"fri", "wed"}}}})
	r.startTx()
	r.waitSets(1)
	p := r.last()
	ps := p.P.Schedule.Periods
	if !equal(r.limits(p), []int64{10, 0, 10, 0, 10}) || ps[1].Start != 7*3600+60 || ps[2].Start != 47*3600+60 || ps[3].Start != 55*3600+60 {
		t.Fatalf("%+v", ps)
	}
}
