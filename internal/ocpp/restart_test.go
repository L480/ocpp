package ocpp

import (
	"context"
	"github.com/L480/plugkeeper/internal/email"
	"github.com/L480/plugkeeper/internal/notify"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// restart kills the server (all connections, the process state) and starts a new one on the same data.
func (h *harness) restart() {
	h.t.Helper()
	h.hs.CloseClientConnections()
	h.hs.Close()
	h.srv.Shutdown()
	h.st.Close()
	st, err := store.Open(h.dir, time.UTC)
	if err != nil {
		h.t.Fatal(err)
	}
	h.st = st
	h.srv = &Server{St: st, BootWait: time.Hour, CallTimeout: 3 * time.Second}
	h.hs = httptest.NewServer(h.srv.Handler())
	h.t.Cleanup(func() { h.hs.Close(); h.srv.Shutdown(); st.Close() })
}

func boot(c *client) {
	c.mustCall("BootNotification", map[string]any{"chargePointVendor": "Vestel", "chargePointModel": "EVC04"})
}

func meter(c *client, id int64, ts time.Time, wh string) {
	c.mustCall("MeterValues", map[string]any{"connectorId": 1, "transactionId": id, "meterValue": []any{map[string]any{
		"timestamp": ts.Format(time.RFC3339), "sampledValue": []any{map[string]any{"value": wh, "measurand": "Energy.Active.Import.Register", "unit": "Wh"}}}}})
}

// (a) The server dies during a session, the charger keeps charging and reconnects after the restart:
// the same session continues, nothing is duplicated, the energy is the final meter difference.
func TestServerRestartDuringSession(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	t0 := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	c := h.connect("/WB1")
	boot(c)
	r := c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 1000, "timestamp": t0.Format(time.RFC3339)})
	id := int64(r["transactionId"].(float64))
	meter(c, id, t0.Add(10*time.Minute), "2000")

	h.restart()

	// the charger reboots its connection: BootNotification arrives while the session is still running
	c = h.connect("/WB1")
	boot(c)
	c.mustCall("StatusNotification", map[string]any{"connectorId": 1, "status": "Charging", "errorCode": "NoError"})
	x, err := h.st.GetSession(bg, id)
	if err != nil || x.State != "active" {
		t.Fatalf("session closed by the restart: %+v %v", x, err)
	}
	meter(c, id, t0.Add(100*time.Minute), "9000") // a gap in the curve, the session goes on
	// a repeated StartTransaction (lost answer) must find the same session
	r = c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 1000, "timestamp": t0.Format(time.RFC3339)})
	if int64(r["transactionId"].(float64)) != id {
		t.Fatalf("a repeated start created another session: %v", r)
	}
	c.mustCall("StopTransaction", map[string]any{"transactionId": id, "meterStop": 12000, "timestamp": t0.Add(150 * time.Minute).Format(time.RFC3339), "idTag": "AB12"})

	l, _ := h.st.Sessions(bg, store.SessionFilter{})
	if l.Totals.Count != 1 {
		t.Fatalf("%d sessions", l.Totals.Count)
	}
	x = l.Items[0]
	if x.ID != id || x.EnergyWh != 11000 || x.State != "completed" || x.NeedsReview || !x.StartedAt.Equal(t0) {
		t.Fatalf("%+v", x)
	}
	d, _ := h.st.SessionDetail(bg, id)
	if len(d.Meter) < 2 {
		t.Fatalf("curve lost: %d points", len(d.Meter))
	}
}

// (b) A session starts and ends completely while the server is down. After reconnecting the charger replays
// everything, some messages twice: exactly one session with the original times and energy.
func TestSessionCompletelyWhileServerDown(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	c := h.connect("/WB1")
	boot(c)
	h.restart() // down; nothing happens on our side meanwhile
	t0 := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)

	c = h.connect("/WB1")
	boot(c) // after every lost connection the charger boots again
	var id int64
	for round := 0; round < 3; round++ { // the queue is replayed again after an unanswered call
		r := c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 5000, "timestamp": t0.Format(time.RFC3339)})
		got := int64(r["transactionId"].(float64))
		if id != 0 && got != id {
			t.Fatalf("round %d: another session %d instead of %d", round, got, id)
		}
		id = got
		meter(c, id, t0.Add(30*time.Minute), "7500")
		boot(c)
		c.mustCall("StopTransaction", map[string]any{"transactionId": id, "meterStop": 9000, "timestamp": t0.Add(90 * time.Minute).Format(time.RFC3339), "idTag": "AB12"})
	}
	l, _ := h.st.Sessions(bg, store.SessionFilter{})
	if l.Totals.Count != 1 {
		t.Fatalf("%d sessions", l.Totals.Count)
	}
	x := l.Items[0]
	if x.EnergyWh != 4000 || x.State != "completed" || !x.StartedAt.Equal(t0) || x.StoppedAt == nil || !x.StoppedAt.Equal(t0.Add(90*time.Minute)) || x.NeedsReview {
		t.Fatalf("%+v", x)
	}
	// the same again for a session that only started during the downtime and is still running
	h.restart()
	c = h.connect("/WB1")
	boot(c)
	t1 := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	r := c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 9000, "timestamp": t1.Format(time.RFC3339)})
	id2 := int64(r["transactionId"].(float64))
	boot(c)
	c.mustCall("StatusNotification", map[string]any{"connectorId": 1, "status": "Charging", "errorCode": "NoError"})
	if y, _ := h.st.GetSession(bg, id2); y.State != "active" || !y.StartedAt.Equal(t1) {
		t.Fatalf("running session closed by BootNotification: %+v", y)
	}
	if !strings.Contains(x.State, "completed") {
		t.Fatal("unreachable")
	}
}

// A webhook endpoint that never answers must not slow down or fail the answers to the charger.
func TestHangingWebhookDoesNotDelayOCPP(t *testing.T) {
	h := newHarness(t)
	h.person("Anna", "AB12")
	stop := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-stop }))
	t.Cleanup(func() { close(stop); hang.Close() })
	svc := notify.New(h.st, email.Config{}, h.srv.Online)
	ch := store.Channel{Name: "hang", Type: "webhook", Enabled: true, Events: []string{"session.started", "session.completed"}, Config: store.ChannelConfig{URL: hang.URL}}
	if err := svc.ValidateChannel(&ch); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.SaveChannel(bg, ch); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { svc.Run(ctx, 90); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	c := h.connect("/WB1")
	boot(c)
	start := time.Now()
	for i := 0; i < 5; i++ {
		r := c.mustCall("StartTransaction", map[string]any{"connectorId": 1, "idTag": "AB12", "meterStart": 100 * i, "timestamp": time.Now().UTC().Add(-time.Duration(10-i) * time.Minute).Format(time.RFC3339)})
		id := int64(r["transactionId"].(float64))
		c.mustCall("StopTransaction", map[string]any{"transactionId": id, "meterStop": 100*i + 50, "timestamp": time.Now().UTC().Add(-time.Duration(10-i) * time.Minute).Add(time.Minute).Format(time.RFC3339), "idTag": "AB12"})
		time.Sleep(300 * time.Millisecond) // give the worker time to be stuck on the hanging endpoint
	}
	if d := time.Since(start) - 1500*time.Millisecond; d > 2*time.Second {
		t.Fatalf("OCPP answers were held up by the webhook: %v over", d)
	}
	if l, _ := h.st.Sessions(bg, store.SessionFilter{}); l.Totals.Count != 5 {
		t.Fatalf("%d sessions", l.Totals.Count)
	}
}

// Chargers that connect while the backend shuts down are waited for or turned away, never left writing to a closed database.
func TestConnectDuringShutdown(t *testing.T) {
	for range 20 {
		h := newHarness(t)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { _, _, _ = h.dial("/WB1", nil) })
		}
		h.srv.Shutdown()
		h.srv.mu.Lock()
		n := len(h.srv.conns)
		h.srv.mu.Unlock()
		if n != 0 {
			t.Fatalf("%d connections after the shutdown", n)
		}
		wg.Wait()
		if h.srv.Online("WB1") {
			t.Fatal("a charger connected after the shutdown")
		}
	}
}
