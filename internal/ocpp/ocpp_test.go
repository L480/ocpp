package ocpp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/L480/plugkeeper/internal/store"
)

var bg = context.Background()

type harness struct {
	t   *testing.T
	st  *store.Store
	srv *Server
	hs  *httptest.Server
	dir string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	loc, _ := time.LoadLocation("Europe/Berlin")
	st, err := store.Open(dir, loc)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateCP(bg, "WB1", "Garage"); err != nil {
		t.Fatal(err)
	}
	srv := &Server{St: st, BootWait: time.Hour, CallTimeout: 3 * time.Second}
	st.OnList = func() { srv.NotifyCardsChanged(false) }
	st.CheckList()
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { hs.Close(); srv.Shutdown(); st.Close() })
	return &harness{t, st, srv, hs, dir}
}

func (h *harness) url(path string) string { return "ws" + strings.TrimPrefix(h.hs.URL, "http") + path }

type client struct {
	t       *testing.T
	ws      *websocket.Conn
	mu      sync.Mutex
	waiting map[string]chan []json.RawMessage
	onCall  func(action string, payload json.RawMessage) (any, string)
	calls   chan string
	idTail  string // appended to the id of every answer, like the firmware with its unterminated buffer
}

func (h *harness) dial(path string, hdr http.Header) (*client, *http.Response, error) {
	ws, resp, err := websocket.Dial(bg, h.url(path), &websocket.DialOptions{Subprotocols: []string{"ocpp1.6"}, HTTPHeader: hdr, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return nil, resp, err
	}
	c := &client{t: h.t, ws: ws, waiting: map[string]chan []json.RawMessage{}, calls: make(chan string, 100)}
	c.onCall = func(string, json.RawMessage) (any, string) { return nil, "NotImplemented" }
	go c.loop()
	h.t.Cleanup(func() { ws.CloseNow() })
	return c, resp, nil
}

func (h *harness) connect(path string) *client {
	h.t.Helper()
	c, _, err := h.dial(path, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func (c *client) loop() {
	for {
		_, data, err := c.ws.Read(bg)
		if err != nil {
			return
		}
		var a []json.RawMessage
		_ = json.Unmarshal(data, &a)
		var id string
		_ = json.Unmarshal(a[1], &id)
		var mt int
		_ = json.Unmarshal(a[0], &mt)
		if mt == 2 {
			var action string
			_ = json.Unmarshal(a[2], &action)
			c.calls <- action
			res, code := c.onCall(action, a[3])
			var out []any
			if code != "" {
				out = []any{4, id + c.idTail, code, "", struct{}{}}
			} else {
				out = []any{3, id + c.idTail, res}
			}
			b, _ := json.Marshal(out)
			_ = c.ws.Write(bg, websocket.MessageText, b)
			continue
		}
		c.mu.Lock()
		ch := c.waiting[id]
		c.mu.Unlock()
		if ch != nil {
			ch <- a
		}
	}
}

// call sends a request and returns the result payload or the CALLERROR code.
func (c *client) call(action string, payload any) (json.RawMessage, string) {
	c.t.Helper()
	return c.raw("m"+action+time.Now().Format("150405.000000"), action, payload)
}

func (c *client) raw(id, action string, payload any) (json.RawMessage, string) {
	c.t.Helper()
	ch := make(chan []json.RawMessage, 1)
	c.mu.Lock()
	c.waiting[id] = ch
	c.mu.Unlock()
	b, _ := json.Marshal([]any{2, id, action, payload})
	if err := c.ws.Write(bg, websocket.MessageText, b); err != nil {
		c.t.Fatal(err)
	}
	return c.await(ch)
}

func (c *client) await(ch chan []json.RawMessage) (json.RawMessage, string) {
	c.t.Helper()
	select {
	case a := <-ch:
		if string(a[0]) == "4" {
			var code string
			_ = json.Unmarshal(a[2], &code)
			return nil, code
		}
		return a[2], ""
	case <-time.After(5 * time.Second):
		c.t.Fatal("no answer")
	}
	return nil, ""
}

func (c *client) mustCall(action string, payload any) map[string]any {
	c.t.Helper()
	r, code := c.call(action, payload)
	if code != "" {
		c.t.Fatalf("%s: CALLERROR %s", action, code)
	}
	var m map[string]any
	_ = json.Unmarshal(r, &m)
	return m
}

func (h *harness) person(name, uid string) int64 {
	id, err := h.st.CreatePerson(bg, store.PersonIn{Name: name})
	if err != nil {
		h.t.Fatal(err)
	}
	if uid != "" {
		if _, err := h.st.CreateCard(bg, uid, "", "rfid", id, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
			h.t.Fatal(err)
		}
	}
	return id
}

func (h *harness) waitOnline(id string, want bool) {
	h.t.Helper()
	for i := 0; i < 100; i++ {
		if h.srv.Online(id) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("online(%s) never became %v", id, want)
}

func TestConnectionRules(t *testing.T) {
	h := newHarness(t)
	_, resp, err := h.dial("/ocpp/NOPE", nil)
	if err == nil || resp == nil || resp.StatusCode != 404 {
		t.Fatalf("unknown id: %v %v", err, resp)
	}
	if u, _ := h.st.UnknownCPs(bg); len(u) != 1 || u[0].ID != "NOPE" {
		t.Fatalf("unknown id not recorded: %+v", u)
	}
	_, resp, err = h.dial("/WB1", http.Header{"Origin": {"https://evil.example"}})
	if err == nil || resp.StatusCode != 403 {
		t.Fatalf("origin: %v", err)
	}
	r, _ := http.Get(h.hs.URL + "/WB1")
	if r.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("plain GET: %d", r.StatusCode)
	}
	h.connect("/WB1")
	h.connect("/some/prefix/WB1") // last segment is the id
	h.waitOnline("WB1", true)
}

func TestBasicAuth(t *testing.T) {
	h := newHarness(t)
	if err := h.st.UpdateCP(bg, "WB1", store.CPPatch{Password: ptr("pw1")}); err != nil {
		t.Fatal(err)
	}
	_, resp, err := h.dial("/WB1", nil)
	if err == nil || resp.StatusCode != 401 {
		t.Fatalf("no password: %v", err)
	}
	hdr := http.Header{}
	hdr.Set("Authorization", "Basic "+b64("WB1:wrong"))
	if _, resp, err = h.dial("/WB1", hdr); err == nil || resp.StatusCode != 401 {
		t.Fatalf("wrong password: %v", err)
	}
	hdr.Set("Authorization", "Basic "+b64("WB1:pw1"))
	if _, _, err = h.dial("/WB1", hdr); err != nil {
		t.Fatalf("good password: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

func TestSessionFlowAndLenientParsing(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	c := h.connect("/WB1")
	boot := c.mustCall("BootNotification", map[string]any{"chargePointVendor": "Acme", "chargePointModel": "X1", "firmwareVersion": "1.2"})
	if boot["status"] != "Accepted" || boot["interval"].(float64) != 300 {
		t.Fatalf("%v", boot)
	}
	c.mustCall("StatusNotification", map[string]any{"connectorId": "1", "status": "available", "errorCode": "NoError"})
	a := c.mustCall("Authorize", map[string]any{"idTag": "ab12"})
	info := a["idTagInfo"].(map[string]any)
	if info["status"] != "Accepted" || !strings.HasPrefix(info["parentIdTag"].(string), "P") {
		t.Fatalf("%v", info)
	}
	// strings for numbers, no time zone, fractional seconds, unknown fields
	s := c.mustCall("StartTransaction", map[string]any{"connectorId": "1", "idTag": "AB12", "meterStart": "1000.0", "timestamp": "2026-03-10T08:00:00.123", "foo": 1})
	txid := int64(s["transactionId"].(float64))
	if txid == 0 || s["idTagInfo"].(map[string]any)["status"] != "Accepted" {
		t.Fatalf("%v", s)
	}
	c.mustCall("MeterValues", map[string]any{"connectorId": 1, "transactionId": txid, "meterValue": []any{map[string]any{"timestamp": "2026-03-10T08:30:00Z",
		"sampledValue": []any{map[string]any{"value": "4.5", "unit": "kWh"}, map[string]any{"value": "7.2", "measurand": "Power.Active.Import", "unit": "kW"}}}}})
	x, _ := h.st.GetSession(bg, txid)
	if *x.LastMeterWh != 4500 || x.PersonName != "Anna" || !x.StartedAt.Equal(time.Date(2026, 3, 10, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", x)
	}
	if x.PowerW == nil || *x.PowerW != 7200 {
		t.Fatalf("power %v", x.PowerW)
	}
	c.mustCall("StopTransaction", map[string]any{"transactionId": float64(txid), "meterStop": 9000.4, "timestamp": "2026-03-10T09:00:00Z", "reason": "remote", "idTag": "AB12"})
	x, _ = h.st.GetSession(bg, txid)
	if x.State != "completed" || x.EnergyWh != 8000 || x.StopReason != "Remote" {
		t.Fatalf("%+v", x)
	}
	d, _ := h.st.SessionDetail(bg, txid)
	if len(d.Messages) < 3 { // Start in/out and Stop in/out
		t.Fatalf("raw messages: %d", len(d.Messages))
	}
	cp, _ := h.st.GetCP(bg, "WB1")
	if cp.Vendor != "Acme" || cp.Connectors[0].Status != "Available" {
		t.Fatalf("%+v", cp)
	}
}

func TestMalformedAndUnknown(t *testing.T) {
	h := newHarness(t)
	c := h.connect("/WB1")
	ch := make(chan []json.RawMessage, 1)
	c.mu.Lock()
	c.waiting["bad1"] = ch
	c.mu.Unlock()
	_ = c.ws.Write(bg, websocket.MessageText, []byte(`[2,"bad1","StartTransaction",{"connectorId":`))
	if _, code := c.await(ch); code != "FormationViolation" {
		t.Fatalf("malformed json: %q", code)
	}
	if _, code := c.call("StartTransaction", map[string]any{"connectorId": map[string]any{}}); code != "FormationViolation" {
		t.Fatalf("wrong type: %q", code)
	}
	if _, code := c.call("Teleport", map[string]any{}); code != "NotImplemented" {
		t.Fatalf("unknown action: %q", code)
	}
	if r := c.mustCall("DataTransfer", map[string]any{"vendorId": "x"}); r["status"] != "UnknownVendorId" {
		t.Fatalf("%v", r)
	}
	c.mustCall("DiagnosticsStatusNotification", map[string]any{"status": "Idle"})
	c.mustCall("Heartbeat", map[string]any{}) // connection still open
	log, _ := h.st.Log(bg, "WB1", "Heartbeat", 10)
	if len(log) != 0 {
		t.Fatal("heartbeat logged")
	}
}

func TestDBErrorIsNeverAcknowledged(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	c := h.connect("/WB1")
	c.mustCall("Heartbeat", map[string]any{})
	h.st.Close() // every write fails from now on
	for _, a := range []struct {
		name string
		p    map[string]any
	}{
		{"StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 1, "timestamp": "2026-03-10T08:00:00Z"}},
		{"StopTransaction", map[string]any{"transactionId": 5, "meterStop": 2, "timestamp": "2026-03-10T08:00:00Z"}},
		{"MeterValues", map[string]any{"connectorId": 1, "transactionId": 5, "meterValue": []any{map[string]any{"sampledValue": []any{map[string]any{"value": "1"}}}}}},
	} {
		if _, code := c.call(a.name, a.p); code != "InternalError" {
			t.Fatalf("%s answered %q instead of InternalError", a.name, code)
		}
	}
	st2, err := store.Open(h.dir, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if l, _ := st2.Sessions(bg, store.SessionFilter{}); l.Totals.Count != 0 {
		t.Fatal("something was stored")
	}
}

func TestCommitSurvivesReopen(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	c := h.connect("/WB1")
	r := c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 10, "timestamp": "2026-03-10T08:00:00Z"})
	id := int64(r["transactionId"].(float64))
	h.hs.CloseClientConnections()
	h.st.Close()
	st2, err := store.Open(h.dir, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if x, err := st2.GetSession(bg, id); err != nil || x.State != "active" {
		t.Fatalf("acknowledged session lost: %v", err)
	}
}

func TestOfflineReplayWithOldTimestamps(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	c := h.connect("/WB1")
	old := time.Now().UTC().Add(-72 * time.Hour)
	for i := 0; i < 2; i++ { // the second round is a retransmission after a lost answer
		r := c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 100, "timestamp": old.Format(time.RFC3339)})
		id := int64(r["transactionId"].(float64))
		c.mustCall("StopTransaction", map[string]any{"transactionId": id, "meterStop": 5100, "timestamp": old.Add(2 * time.Hour).Format(time.RFC3339), "idTag": "AB12",
			"transactionData": []any{map[string]any{"timestamp": old.Add(time.Hour).Format(time.RFC3339), "sampledValue": []any{map[string]any{"value": "2600"}}}}})
	}
	l, _ := h.st.Sessions(bg, store.SessionFilter{})
	if l.Totals.Count != 1 {
		t.Fatalf("%d sessions", l.Totals.Count)
	}
	x := l.Items[0]
	if x.NeedsReview || x.EnergyWh != 5000 || x.StartedAt.After(old.Add(time.Second)) || x.State != "completed" {
		t.Fatalf("%+v", x)
	}
	d, _ := h.st.SessionDetail(bg, x.ID)
	if len(d.Meter) != 1 {
		t.Fatalf("meter values: %d", len(d.Meter))
	}
}

func TestNewConnectionReplacesOld(t *testing.T) {
	h := newHarness(t)
	c1 := h.connect("/WB1")
	c1.mustCall("Heartbeat", map[string]any{})
	c2 := h.connect("/WB1")
	c2.mustCall("Heartbeat", map[string]any{})
	if _, _, err := c1.ws.Read(bg); err == nil {
		t.Fatal("old connection still open")
	}
	h.waitOnline("WB1", true)
}

func TestPingDropOnlyWhenSilent(t *testing.T) {
	h := newHarness(t)
	h.srv.PingEvery, h.srv.PingTimeout, h.srv.IdleDrop = 40*time.Millisecond, 40*time.Millisecond, 120*time.Millisecond
	h.hs.Close()
	h.hs = httptest.NewServer(h.srv.Handler())
	t.Cleanup(h.hs.Close)
	alive := h.connect("/WB1") // reads, so pongs flow
	alive.mustCall("Heartbeat", map[string]any{})
	time.Sleep(400 * time.Millisecond)
	if !h.srv.Online("WB1") {
		t.Fatal("responsive connection dropped")
	}
	ws, _, err := websocket.Dial(bg, h.url("/WB2"), nil)
	_ = ws
	_ = err
	h.st.CreateCP(bg, "WB2", "")
	silent, _, err := websocket.Dial(bg, h.url("/WB2"), &websocket.DialOptions{Subprotocols: []string{"ocpp1.6"}})
	if err != nil {
		t.Fatal(err)
	}
	defer silent.CloseNow() // never reads: no pong
	h.waitOnline("WB2", true)
	for i := 0; i < 100 && h.srv.Online("WB2"); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if h.srv.Online("WB2") {
		t.Fatal("silent connection not dropped")
	}
}

func TestBootRunsConfigAndListSync(t *testing.T) {
	h := newHarness(t)
	p := h.person("Anna", "AB12")
	_, _ = h.st.CreateCard(bg, "CD34", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	blocked := "blocked"
	_ = h.st.UpdateCard(bg, 2, store.CardPatch{Status: &blocked})
	c := h.connect("/WB1")
	var mu sync.Mutex
	var sent []map[string]any
	version, rewrites := -1, 0 // like the Vestel: -1 until LocalAuthListEnabled is written again
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		mu.Lock()
		defer mu.Unlock()
		switch action {
		case "GetConfiguration":
			return map[string]any{"configurationKey": []any{
				map[string]any{"key": "SupportedFeatureProfiles", "readonly": "true", "value": "Core,LocalAuthListManagement"},
				map[string]any{"key": "LocalAuthListEnabled", "readonly": false, "value": "TRUE"}}}, ""
		case "ChangeConfiguration":
			rewrites++
			if version < 0 {
				version = 0
			}
			return map[string]any{"status": "Accepted"}, ""
		case "GetLocalListVersion":
			return map[string]any{"listVersion": version}, ""
		case "SendLocalList":
			var m map[string]any
			_ = json.Unmarshal(payload, &m)
			sent = append(sent, m)
			if version >= 0 {
				version = int(m["listVersion"].(float64))
			}
			return map[string]any{"status": "Accepted"}, ""
		case "TriggerMessage":
			return map[string]any{"status": "Accepted"}, ""
		}
		return nil, "NotImplemented"
	}
	c.mustCall("BootNotification", map[string]any{"chargePointVendor": "A", "chargePointModel": "B"})
	waitFor(t, func() bool { _, _, s, _ := h.st.ListState(bg, "WB1"); return s == "in sync" })
	mu.Lock()
	defer mu.Unlock()
	if rewrites != 1 {
		t.Fatalf("LocalAuthListEnabled rewritten %d times", rewrites)
	}
	if len(sent) != 1 || sent[0]["updateType"] != "Full" {
		t.Fatalf("%v", sent)
	}
	list := sent[0]["localAuthorizationList"].([]any)
	if len(list) != 2 {
		t.Fatalf("%v", list)
	}
	first := list[0].(map[string]any)["idTagInfo"].(map[string]any)
	second := list[1].(map[string]any)["idTagInfo"].(map[string]any)
	if first["status"] != "Accepted" || second["status"] != "Blocked" || first["parentIdTag"] == nil {
		t.Fatalf("%v %v", first, second)
	}
	cp, _ := h.st.GetCP(bg, "WB1")
	if len(cp.Config) != 2 || cp.Config[1].Value != "TRUE" {
		t.Fatalf("config %+v", cp.Config)
	}
	select {
	case <-time.After(2 * time.Second):
		t.Fatal("no TriggerMessage for the unknown connector status")
	case <-c.calls:
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func TestListChunksAndNotSupported(t *testing.T) {
	h := newHarness(t)
	p := h.person("Anna", "")
	for _, u := range []string{"A1", "A2", "A3", "A4", "A5"} {
		_, _ = h.st.CreateCard(bg, u, "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	c := h.connect("/WB1")
	var mu sync.Mutex
	var types []string
	var versions []float64
	cleared, version := 0, 0
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		mu.Lock()
		defer mu.Unlock()
		switch action {
		case "GetConfiguration":
			return map[string]any{"configurationKey": []any{map[string]any{"key": "SendLocalListMaxLength", "readonly": true, "value": "2"}}}, ""
		case "GetLocalListVersion":
			return map[string]any{"listVersion": fmt.Sprint(version)}, ""
		case "SendLocalList":
			var m map[string]any
			_ = json.Unmarshal(payload, &m)
			types = append(types, m["updateType"].(string))
			versions = append(versions, m["listVersion"].(float64))
			version = int(m["listVersion"].(float64))
			return map[string]any{"status": "Accepted"}, ""
		case "ClearCache":
			cleared++
			return map[string]any{"status": "Accepted"}, ""
		}
		return nil, "NotImplemented"
	}
	c.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { _, _, s, _ := h.st.ListState(bg, "WB1"); return s == "in sync" })
	mu.Lock()
	if strings.Join(types, ",") != "Full,Differential,Differential" || versions[0] != 1 || versions[2] != 3 {
		t.Fatalf("%v %v", types, versions)
	}
	mu.Unlock()
	if v, _, _, _ := h.st.ListState(bg, "WB1"); v != 3 {
		t.Fatalf("stored version %d", v)
	}

	// a charger without list support: only ClearCache
	h2 := newHarness(t)
	c2 := h2.connect("/WB1")
	c2.onCall = func(action string, payload json.RawMessage) (any, string) {
		switch action {
		case "GetLocalListVersion", "SendLocalList":
			return nil, "NotSupported"
		case "ClearCache":
			mu.Lock()
			cleared++
			mu.Unlock()
			return map[string]any{"status": "Accepted"}, ""
		}
		return nil, "NotImplemented"
	}
	c2.mustCall("BootNotification", map[string]any{})
	waitFor(t, func() bool { _, _, s, _ := h2.st.ListState(bg, "WB1"); return s == "not supported" })
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return cleared > 0 })
}

func TestCommandsAndOffline(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	if err := h.srv.RemoteStart(bg, "WB1", 1, "AB12", store.CurrentChange{}); err != ErrOffline {
		t.Fatalf("offline: %v", err)
	}
	c := h.connect("/WB1")
	h.waitOnline("WB1", true)
	status := "Accepted"
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		return map[string]any{"status": status}, ""
	}
	if err := h.srv.RemoteStart(bg, "WB1", 1, "AB12", store.CurrentChange{}); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.RemoteStart(bg, "WB1", 1, "UNKNOWN", store.CurrentChange{}); err == nil {
		t.Fatal("unknown card may not remote start")
	}
	status = "Rejected"
	err := h.srv.Reset(bg, "WB1", "soft")
	if err == nil || !strings.Contains(err.Error(), "Rejected") {
		t.Fatalf("%v", err)
	}
	// a charger that never answers times out
	c.onCall = func(string, json.RawMessage) (any, string) { time.Sleep(4 * time.Second); return map[string]any{}, "" }
	if err := h.srv.ClearCache(bg, "WB1"); err != ErrTimeout {
		t.Fatalf("%v", err)
	}
}

func TestApplyRecommendedCaseInsensitive(t *testing.T) {
	h := newHarness(t)
	c := h.connect("/WB1")
	h.waitOnline("WB1", true)
	var changed []string
	var mu sync.Mutex
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		switch action {
		case "GetConfiguration":
			return map[string]any{"configurationKey": []any{
				map[string]any{"key": "LocalAuthListEnabled", "value": "TRUE"},
				map[string]any{"key": "AllowOfflineTxForUnknownId", "value": "TRUE"},
				map[string]any{"key": "MeterValueSampleInterval", "value": "60"},
				map[string]any{"key": "MeterValuesSampledData", "value": "Energy.Active.Import.Register"},
			}}, ""
		case "ChangeConfiguration":
			var m map[string]string
			_ = json.Unmarshal(payload, &m)
			mu.Lock()
			changed = append(changed, m["key"]+"="+m["value"])
			mu.Unlock()
			return map[string]any{"status": "Accepted"}, ""
		}
		return nil, "NotImplemented"
	}
	res, err := h.srv.ApplyRecommended(bg, "WB1")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(changed, ";") != "AllowOfflineTxForUnknownId=false;MeterValuesSampledData=Energy.Active.Import.Register,Power.Active.Import,Current.Import,Voltage" || len(res) != 2 {
		t.Fatalf("%v %v", changed, res)
	}
}

func TestLimitSendsOneRemoteStop(t *testing.T) {
	h := newHarness(t)
	lim := int64(1000)
	p, _ := h.st.CreatePerson(bg, store.PersonIn{Name: "Ben", MonthlyLimitWh: &lim})
	_, _ = h.st.CreateCard(bg, "B1", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	c := h.connect("/WB1")
	stops := make(chan json.RawMessage, 5)
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		if action == "RemoteStopTransaction" {
			stops <- payload
		}
		return map[string]any{"status": "Accepted"}, ""
	}
	r := c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "B1", "meterStart": 0, "timestamp": time.Now().UTC().Format(time.RFC3339)})
	id := r["transactionId"]
	for _, v := range []string{"600", "1200", "1500"} {
		c.mustCall("MeterValues", map[string]any{"connectorId": 1, "transactionId": id, "meterValue": []any{map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339),
			"sampledValue": []any{map[string]any{"value": v}}}}})
		time.Sleep(1100 * time.Millisecond) // distinct timestamps
	}
	select {
	case <-stops:
	case <-time.After(2 * time.Second):
		t.Fatal("no RemoteStopTransaction")
	}
	select {
	case <-stops:
		t.Fatal("second RemoteStopTransaction")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestSamplesUnitsAndPhases(t *testing.T) {
	mv := func(vals ...sampledValue) []meterValue {
		return []meterValue{{Timestamp: ftime{time.Now(), true}, Sampled: vals}}
	}
	// kWh and kW
	s := samples(mv(sampledValue{Value: "12.345", Unit: "kWh"}, sampledValue{Value: "11", Measurand: "Power.Active.Import", Unit: "kW"}))
	if *s[0].EnergyWh != 12345 || *s[0].PowerW != 11000 {
		t.Fatalf("%d %d", *s[0].EnergyWh, *s[0].PowerW)
	}
	// per-phase power is summed when there is no total
	s = samples(mv(sampledValue{Value: "100", Measurand: "Power.Active.Import", Phase: "L1", Unit: "W"}, sampledValue{Value: "200", Measurand: "Power.Active.Import", Phase: "L2-N"},
		sampledValue{Value: "300", Measurand: "Power.Active.Import", Phase: "L3"}))
	if *s[0].PowerW != 600 || s[0].EnergyWh != nil {
		t.Fatalf("%v", s[0].PowerW)
	}
	// a total wins over phases; EV-side and per-phase energy are ignored; default measurand is energy in Wh
	s = samples(mv(sampledValue{Value: "900", Measurand: "Power.Active.Import"}, sampledValue{Value: "100", Measurand: "Power.Active.Import", Phase: "L1"},
		sampledValue{Value: "55", Location: "EV", Measurand: "Energy.Active.Import.Register"}, sampledValue{Value: "77"}))
	if *s[0].PowerW != 900 || *s[0].EnergyWh != 77 {
		t.Fatalf("%v %v", *s[0].PowerW, *s[0].EnergyWh)
	}
}

func TestLenientTypes(t *testing.T) {
	var r startReq
	if err := json.Unmarshal([]byte(`{"connectorId":"2","idTag":12345,"meterStart":10.6,"timestamp":"2026-03-10 08:00:00"}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Connector != 2 || r.IDTag != "12345" || r.MeterStart.V != 11 || !r.MeterStart.OK || !r.Timestamp.OK {
		t.Fatalf("%+v", r)
	}
	for _, s := range []string{"2026-03-10T08:00:00Z", "2026-03-10T08:00:00.5+01:00", "2026-03-10T08:00:00", "2026-03-10T08:00:00+0100"} {
		if _, ok := parseTime(s); !ok {
			t.Errorf("cannot parse %s", s)
		}
	}
	if canon("sUSPENDEDev") != "SuspendedEV" || canon("weird") != "weird" {
		t.Fatal("canon")
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// switching the local list on fills it at once, not with the next card change
func TestApplyRecommendedSyncsTheListItSwitchedOn(t *testing.T) {
	h := newHarness(t)
	p, _ := h.st.CreatePerson(bg, store.PersonIn{Name: "Anna"})
	_, _ = h.st.CreateCard(bg, "A1", "", "rfid", p, nil, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	c := h.connect("/WB1")
	h.waitOnline("WB1", true)
	var mu sync.Mutex
	on, version := "FALSE", 0
	sent := make(chan struct{}, 4)
	c.onCall = func(action string, payload json.RawMessage) (any, string) {
		mu.Lock()
		defer mu.Unlock()
		switch action {
		case "GetConfiguration":
			return map[string]any{"configurationKey": []any{
				map[string]any{"key": "SupportedFeatureProfiles", "readonly": true, "value": "Core,LocalAuthListManagement"},
				map[string]any{"key": "LocalAuthListEnabled", "value": on}}}, ""
		case "ChangeConfiguration":
			var m map[string]string
			_ = json.Unmarshal(payload, &m)
			if m["key"] == "LocalAuthListEnabled" {
				on = "TRUE"
			}
			return map[string]any{"status": "Accepted"}, ""
		case "GetLocalListVersion":
			return map[string]any{"listVersion": version}, ""
		case "SendLocalList":
			var m map[string]any
			_ = json.Unmarshal(payload, &m)
			version = int(m["listVersion"].(float64))
			sent <- struct{}{}
			return map[string]any{"status": "Accepted"}, ""
		}
		return nil, "NotImplemented"
	}
	if _, err := h.srv.ApplyRecommended(bg, "WB1"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sent:
	case <-time.After(3 * time.Second):
		t.Fatal("the list was not sent")
	}
}
