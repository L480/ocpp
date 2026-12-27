package ocpp

import (
	"encoding/json"
	"github.com/L480/plugkeeper/internal/store"
	"regexp"
	"sync"
	"testing"
	"time"
)

type listCharger struct {
	mu        sync.Mutex
	enabled   string // reported LocalAuthListEnabled
	version   int
	needWrite bool // answers -1 until LocalAuthListEnabled was written
	forget    bool // accepts SendLocalList but never changes its version
	hang      bool // applies SendLocalList but answers late
	writes    int
}

func (l *listCharger) handler(c *client) {
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		switch action {
		case "GetConfiguration":
			return map[string]any{"configurationKey": []any{
				map[string]any{"key": "SupportedFeatureProfiles", "readonly": true, "value": "Core,LocalAuthListManagement"},
				map[string]any{"key": "LocalAuthListEnabled", "readonly": false, "value": l.enabled}}}, ""
		case "ChangeConfiguration":
			l.writes++
			l.needWrite = false
			return map[string]any{"status": "Accepted"}, ""
		case "GetLocalListVersion":
			if l.needWrite {
				return map[string]any{"listVersion": -1}, ""
			}
			return map[string]any{"listVersion": l.version}, ""
		case "SendLocalList":
			var m map[string]any
			_ = json.Unmarshal(payload, &m)
			if !l.forget {
				l.version = int(m["listVersion"].(float64))
			}
			if l.hang {
				l.mu.Unlock()
				time.Sleep(3500 * time.Millisecond)
				l.mu.Lock()
			}
			return map[string]any{"status": "Accepted"}, ""
		}
		return nil, "NotImplemented"
	}
}

func listStatus(h *harness) string { _, _, s, _ := h.st.ListState(bg, "WB1"); return s }

func TestListVersionMinusOneIsFixedOncePerConnection(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	l := &listCharger{enabled: "TRUE", version: 0, needWrite: true}
	c := h.connect("/WB1")
	l.handler(c)
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { return listStatus(h) == "in sync" })
	// a second sync on the same connection must not write the setting again and must not resend the list
	h.srv.NotifyCardsChanged(false)
	time.Sleep(300 * time.Millisecond)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.writes != 1 || l.version != 1 {
		t.Fatalf("writes %d, version %d", l.writes, l.version)
	}
}

func TestListDisabledOnChargerIsNotSwitchedOn(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	l := &listCharger{enabled: "FALSE", needWrite: true}
	c := h.connect("/WB1")
	l.handler(c)
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { return listStatus(h) != "" && listStatus(h) != "pending" })
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.writes != 0 {
		t.Fatal("changed a setting that is off")
	}
	if s := listStatus(h); s == "in sync" || len(s) < 10 {
		t.Fatalf("status %q", s)
	}
}

func TestListNotConfirmedByCharger(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	l := &listCharger{enabled: "TRUE", forget: true}
	c := h.connect("/WB1")
	l.handler(c)
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { return listStatus(h) == "sent, not confirmed by the charger" })
}

func TestListAppliedDespiteTimeout(t *testing.T) {
	h := newHarness(t)
	h.srv.CallTimeout = 3 * time.Second
	h.person("Anna", "AB12")
	l := &listCharger{enabled: "TRUE", hang: true}
	c := h.connect("/WB1")
	l.handler(c)
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { return listStatus(h) == "in sync" })
}

func TestConfigReadonlyAsString(t *testing.T) {
	h := newHarness(t)
	c := h.connect("/WB1")
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		if action == "GetConfiguration" {
			return map[string]any{"configurationKey": []any{
				map[string]any{"key": "A", "readonly": "true", "value": "1"},
				map[string]any{"key": "B", "readonly": "FALSE", "value": "2"}}}, ""
		}
		return nil, "NotImplemented"
	}
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { cp, _ := h.st.GetCP(bg, "WB1"); return len(cp.Config) == 2 })
	cp, _ := h.st.GetCP(bg, "WB1")
	if !cp.Config[0].Readonly || cp.Config[1].Readonly {
		t.Fatalf("%+v", cp.Config)
	}
}

func TestMessageIDIsAUUID(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := msgID()
		if !re.MatchString(id) || seen[id] {
			t.Fatalf("bad or repeated id %q", id)
		}
		seen[id] = true
	}
}

// The Vestel answers with the tail of an older, longer id; with one call in flight that is accepted.
func TestDamagedAnswerIDIsAccepted(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	l := &listCharger{enabled: "TRUE"}
	c := h.connect("/WB1")
	l.handler(c)
	c.idTail = "2a-8b1f-bf1eebdc8041"
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { return listStatus(h) == "in sync" })
	st, err := h.srv.ChangeConfig(bg, "WB1", "X", "1")
	if err != nil || st == "" {
		t.Fatalf("%q %v", st, err)
	}
}

func TestIdleMeterValuesAndVendorChatterAreNotLogged(t *testing.T) {
	h := newHarness(t)
	c := h.connect("/WB1")
	c.onCall = func(string, json.RawMessage) (any, string) { return nil, "NotImplemented" }
	c.mustCall("BootNotification", map[string]any{})
	idle := map[string]any{"connectorId": 0, "meterValue": []any{map[string]any{"timestamp": "2026-12-27T10:00:00Z",
		"sampledValue": []any{map[string]any{"value": "100"}}}}}
	c.mustCall("MeterValues", idle)
	for i := 0; i < 3; i++ {
		c.mustCall("DataTransfer", map[string]any{"vendorId": "VESTEL", "messageId": "CT-StationCurrentInformation", "data": "{}"})
	}
	c.mustCall("DataTransfer", map[string]any{"vendorId": "VESTEL", "messageId": "Other"})
	if l, _ := h.st.Log(bg, "WB1", "MeterValues", 10); len(l) != 0 {
		t.Fatalf("idle readings logged: %d", len(l))
	}
	// the answer is logged just after it is sent
	waitFor(t, func() bool { l, _ := h.st.Log(bg, "WB1", "DataTransfer", 10); return len(l) == 4 }) // 1 + answer, 1 other + answer
	// readings of a session are logged
	o, err := h.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "AB12", MeterStart: 100})
	if err != nil {
		t.Fatal(err)
	}
	idle["transactionId"] = o.ID
	c.mustCall("MeterValues", idle)
	waitFor(t, func() bool { l, _ := h.st.Log(bg, "WB1", "MeterValues", 10); return len(l) == 2 })
}

func TestGetConfigurationFallsBackToKeys(t *testing.T) {
	h := newHarness(t)
	c := h.connect("/WB1")
	var mu sync.Mutex
	var calls []string
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		if action != "GetConfiguration" {
			return nil, "NotImplemented"
		}
		var m map[string]any
		_ = json.Unmarshal(payload, &m)
		mu.Lock()
		defer mu.Unlock()
		if _, keyed := m["key"]; !keyed {
			calls = append(calls, "all")
			return nil, "InternalError"
		}
		calls = append(calls, "keys")
		return map[string]any{"configurationKey": []any{map[string]any{"key": "LocalAuthListEnabled", "readonly": false, "value": "true"}},
			"unknownKey": []any{"Other"}}, ""
	}
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { cp, _ := h.st.GetCP(bg, "WB1"); return len(cp.Config) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != "all" || calls[1] != "keys" {
		t.Fatalf("%v", calls)
	}
}

// Frames seen from the Vestel: an empty sampledValue list or an empty value is still answered with a result.
func TestOddMeterValueFramesAreAnswered(t *testing.T) {
	h := newHarness(t)
	c := h.connect("/WB1")
	c.onCall = func(string, json.RawMessage) (any, string) { return nil, "NotImplemented" }
	c.mustCall("BootNotification", map[string]any{})
	o, err := h.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "AB12", MeterStart: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, mv := range []any{
		[]any{map[string]any{"timestamp": "2026-12-27T10:00:00Z", "sampledValue": []any{}}},
		[]any{map[string]any{"timestamp": "2026-12-27T10:00:00Z", "sampledValue": []any{map[string]any{"value": ""}}}},
		[]any{map[string]any{"timestamp": "2026-12-27T10:00:00Z", "sampledValue": []any{map[string]any{"value": "   ", "measurand": "Energy.Active.Import.Register"}}}},
		[]any{map[string]any{"timestamp": "2026-12-27T10:00:00Z"}},
		[]any{},
	} {
		if _, code := c.call("MeterValues", map[string]any{"connectorId": 1, "transactionId": o.ID, "meterValue": mv}); code != "" {
			t.Fatalf("%v answered with %s", mv, code)
		}
	}
}

// The exact frames of a PowerLoss snapshot followed by the real end of the charge.
func TestProvisionalStopOverOCPP(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	c := h.connect("/WB1")
	c.onCall = func(string, json.RawMessage) (any, string) { return nil, "NotImplemented" }
	c.mustCall("BootNotification", map[string]any{})
	now := time.Now().UTC().Truncate(time.Second)
	f := func(d time.Duration) string { return now.Add(d).Format("2006-01-02T15:04:05Z") }
	res, _ := c.call("StartTransaction", map[string]any{"connectorId": 1, "idTag": "ab12", "meterStart": 100000, "timestamp": f(-3 * time.Hour)})
	var st struct{ TransactionID int64 }
	_ = json.Unmarshal(res, &st)
	stop := func(m int, d time.Duration, why string) {
		c.mustCall("StopTransaction", map[string]any{"transactionId": st.TransactionID, "meterStop": m, "timestamp": f(d), "reason": why})
	}
	stop(105000, -2*time.Hour, "PowerLoss")
	c.mustCall("MeterValues", map[string]any{"connectorId": 1, "transactionId": st.TransactionID, "meterValue": []any{map[string]any{"timestamp": f(-90 * time.Minute),
		"sampledValue": []any{map[string]any{"value": "108000"}}}}})
	stop(110000, -time.Hour, "EVDisconnected")
	x, err := h.st.GetSession(bg, st.TransactionID)
	if err != nil || x.EnergyWh != 10000 || x.State != "completed" || x.StopReason != "EVDisconnected" {
		t.Fatalf("%+v %v", x, err)
	}
}
