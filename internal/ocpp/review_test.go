package ocpp

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// A charger never gets a rejection for odd numbers: the message is stored and the session goes to review.
func TestBrokenNumbersAreStoredNotRejected(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	c := h.connect("/WB1")
	c.onCall = func(string, json.RawMessage) (any, string) { return nil, "NotImplemented" }
	c.mustCall("BootNotification", map[string]any{})
	now := time.Now().UTC().Truncate(time.Second)
	for i, ms := range []any{nil, "NaN", "abc", 1e300, "Infinity", ""} {
		p := map[string]any{"connectorId": 1, "idTag": "AB12", "timestamp": now.Add(time.Duration(i) * time.Hour).Format(time.RFC3339), "meterStart": ms}
		if _, code := c.call("StartTransaction", p); code != "" {
			t.Fatalf("meterStart %v: %s", ms, code)
		}
	}
	// no meterStart at all
	if _, code := c.call("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "timestamp": now.Add(9 * time.Hour).Format(time.RFC3339)}); code != "" {
		t.Fatal(code)
	}
	l, _ := h.st.Sessions(bg, store.SessionFilter{})
	if l.Totals.Count != 7 {
		t.Fatalf("%d sessions", l.Totals.Count)
	}
	for _, x := range l.Items {
		if x.MeterStartWh != nil || !x.NeedsReview || x.ReviewReasons[len(x.ReviewReasons)-1] != "no-meter-start" && x.ReviewReasons[0] != "no-meter-start" {
			t.Fatalf("%+v", x)
		}
	}
	// stops: unusable meterStop, unusable or missing transactionId
	id := l.Items[0].ID
	for _, p := range []map[string]any{
		{"transactionId": id, "meterStop": "NaN", "timestamp": now.Add(20 * time.Hour).Format(time.RFC3339)},
		{"transactionId": "x", "meterStop": 5000, "timestamp": now.Add(21 * time.Hour).Format(time.RFC3339)},
		{"meterStop": 6000, "timestamp": now.Add(22 * time.Hour).Format(time.RFC3339)},
		{"transactionId": nil, "meterStop": nil, "timestamp": now.Add(23 * time.Hour).Format(time.RFC3339)},
	} {
		if _, code := c.call("StopTransaction", p); code != "" {
			t.Fatalf("%v: %s", p, code)
		}
	}
	l, _ = h.st.Sessions(bg, store.SessionFilter{})
	if l.Totals.Count != 10 { // 7 + three orphans (the fourth is a repeated nameless one)
		t.Fatalf("%d sessions", l.Totals.Count)
	}
	for _, x := range l.Items {
		if x.Billed || !x.NeedsReview {
			t.Fatalf("%+v", x)
		}
	}
}

func TestReadingsOfUnknownTransactionAreKeptAndAttachNowhere(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	c := h.connect("/WB1")
	c.onCall = func(string, json.RawMessage) (any, string) { return nil, "NotImplemented" }
	c.mustCall("BootNotification", map[string]any{})
	res, _ := c.call("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 200000, "timestamp": time.Now().UTC().Format(time.RFC3339)})
	var st struct{ TransactionID int64 }
	_ = json.Unmarshal(res, &st)
	mv := func(tx any, wh string) {
		c.mustCall("MeterValues", map[string]any{"connectorId": 1, "transactionId": tx, "meterValue": []any{map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339),
			"sampledValue": []any{map[string]any{"value": wh}}}}})
	}
	mv(st.TransactionID+1, "220000")
	if x, _ := h.st.GetSession(bg, st.TransactionID); x.LastMeterWh != nil || x.EnergyWh != 0 {
		t.Fatalf("an unknown id changed the open session: %+v", x)
	}
	// the frame stays for the full retention, an ordinary reading frame goes after a week
	mv(st.TransactionID, "200500")
	waitFor(t, func() bool { l, _ := h.st.Log(bg, "WB1", "MeterValues", 20); return len(l) >= 4 })
	h.st.Now = func() time.Time { return time.Now().AddDate(0, 0, 10) }
	if _, err := h.st.PruneLog(bg, 90); err != nil {
		t.Fatal(err)
	}
	l, _ := h.st.Log(bg, "WB1", "MeterValues", 20)
	kept := 0
	for _, e := range l {
		if e.Dir == "in" {
			kept++
		}
	}
	if kept != 1 {
		t.Fatalf("%d incoming reading frames left, want only the one of the unknown transaction", kept)
	}
	// an id of 0 or -1 is unknown as well: raw log only
	mv(0, "201000")
	mv(-1, "201500")
	if x, _ := h.st.GetSession(bg, st.TransactionID); *x.LastMeterWh != 200500 {
		t.Fatalf("%+v", x)
	}
}

// A person who reached the monthly limit becomes Blocked in the charger's list, and the list is pushed at once.
func TestLimitReachedPushesBlockedList(t *testing.T) {
	h := newHarness(t)
	lim := int64(1000)
	p, _ := h.st.CreatePerson(bg, store.PersonIn{Name: "Ben", MonthlyLimitWh: &lim})
	_, _ = h.st.CreateCard(bg, "B1", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	l := &listCharger{enabled: "TRUE"}
	var mu sync.Mutex
	var last []any
	c := h.connect("/WB1")
	l.handler(c)
	inner := c.onCall
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		if action == "SendLocalList" {
			var m map[string]any
			_ = json.Unmarshal(payload, &m)
			mu.Lock()
			last, _ = m["localAuthorizationList"].([]any)
			mu.Unlock()
		}
		if action == "RemoteStopTransaction" {
			return map[string]any{"status": "Accepted"}, ""
		}
		return inner(action, payload)
	}
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { return listStatus(h) == "in sync" })
	res, _ := c.call("StartTransaction", map[string]any{"connectorId": 1, "idTag": "B1", "meterStart": 0, "timestamp": time.Now().UTC().Format(time.RFC3339)})
	var st struct{ TransactionID int64 }
	_ = json.Unmarshal(res, &st)
	c.mustCall("MeterValues", map[string]any{"connectorId": 1, "transactionId": st.TransactionID, "meterValue": []any{map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339),
		"sampledValue": []any{map[string]any{"value": "1500"}}}}})
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		if len(last) == 0 {
			return false
		}
		info := last[0].(map[string]any)["idTagInfo"].(map[string]any)
		return info["status"] == "Blocked"
	})
}
