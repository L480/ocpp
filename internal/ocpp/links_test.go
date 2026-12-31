package ocpp

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

type linkRig struct {
	*hookRig
	anna, bob store.Card
	stops     atomic.Int64 // the transaction id of the last remote stop
	nStops    atomic.Int32
}

func newLinkRig(t *testing.T) *linkRig {
	r := &linkRig{hookRig: newHookRig(t)}
	r.srv.LinkHold, r.srv.LinkPause = time.Nanosecond, time.Nanosecond
	cards, _ := r.st.ListCards(bg, false)
	r.anna, r.bob = cards[0], cards[1]
	start := r.c.onCall
	r.c.onCall = func(action string, p json.RawMessage) (any, string) {
		if action != "RemoteStopTransaction" {
			return start(action, p)
		}
		var b struct {
			ID int64 `json:"transactionId"`
		}
		_ = json.Unmarshal(p, &b)
		r.stops.Store(b.ID)
		r.nStops.Add(1)
		return map[string]any{"status": r.status.Load()}, ""
	}
	return r
}

func (r *linkRig) startWant(c store.Card, want string, starts int32) {
	r.t.Helper()
	got, err := r.srv.StartByLink(bg, "WB1", c, store.CurrentChange{})
	if err != nil || got != want || r.starts.Load() != starts {
		r.t.Fatalf("%q %v (want %q), %d commands (want %d)", got, err, want, r.starts.Load(), starts)
	}
}

func (r *linkRig) stopWant(c store.Card, want string, stops int32) {
	r.t.Helper()
	got, err := r.srv.StopByLink(bg, "WB1", c)
	if err != nil || got != want || r.nStops.Load() != stops {
		r.t.Fatalf("%q %v (want %q), %d commands (want %d)", got, err, want, r.nStops.Load(), stops)
	}
}

func (r *linkRig) session(c store.Card) int64 {
	r.t.Helper()
	o, err := r.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: c.UID, TS: time.Now(), HasTS: true})
	if err != nil {
		r.t.Fatal(err)
	}
	return o.ID
}

// not every charger reports a car before a card is used, so the status decides nothing
func TestLinkStartsWhateverTheStatus(t *testing.T) {
	r := newLinkRig(t)
	for i, s := range []string{"Available", "Preparing", "Finishing"} {
		r.plug(s)
		r.startWant(r.anna, store.HookStarted, int32(i+1))
	}
}

func TestLinkStopsOnlyItsOwnSession(t *testing.T) {
	r := newLinkRig(t)
	r.stopWant(r.anna, store.LinkNotRunning, 0)
	id := r.session(r.bob)
	r.startWant(r.anna, store.HookBusy, 0)
	r.stopWant(r.anna, store.LinkNotRunning, 0)
	r.startWant(r.bob, store.HookAlreadyStarted, 0)
	r.stopWant(r.bob, store.LinkStopped, 1)
	if r.stops.Load() != id {
		t.Fatalf("stopped %d, want %d", r.stops.Load(), id)
	}
	r.status.Store("Rejected")
	r.stopWant(r.bob, store.HookRejected, 2)
}

func TestLinkCannotHammerTheCharger(t *testing.T) {
	r := newLinkRig(t)
	r.srv.LinkPause = 150 * time.Millisecond
	r.status.Store("Rejected")
	r.startWant(r.anna, store.HookRejected, 1)
	r.startWant(r.anna, store.LinkWait, 1)
	r.startWant(r.bob, store.LinkWait, 1)
	time.Sleep(200 * time.Millisecond)
	r.status.Store("Accepted")
	r.srv.LinkHold = 400 * time.Millisecond
	r.startWant(r.anna, store.HookStarted, 2)
	time.Sleep(200 * time.Millisecond) // the pause is over, the hold after an accepted start is not
	r.startWant(r.anna, store.LinkWait, 2)
	r.session(r.anna)
	r.stopWant(r.anna, store.LinkStopped, 1)
	r.stopWant(r.anna, store.LinkWait, 1)
}

func TestLinkRefusals(t *testing.T) {
	r := newLinkRig(t)
	blocked := "blocked"
	if err := r.st.UpdateCard(bg, r.anna.ID, store.CardPatch{Status: &blocked}); err != nil {
		t.Fatal(err)
	}
	r.startWant(r.anna, store.HookCardRefused, 0)
	r.session(r.anna)
	r.stopWant(r.anna, store.LinkStopped, 1) // stopping stays possible
	r.c.ws.CloseNow()
	r.waitOnline("WB1", false)
	r.startWant(r.anna, store.HookOffline, 0)
	r.stopWant(r.anna, store.HookOffline, 1)
}

// a digital card handed to Ben while a charge of Anna's runs: the link must not see or touch that charge
func TestLinkIgnoresTheChargeOfTheCardsPreviousPerson(t *testing.T) {
	r := newLinkRig(t)
	r.session(r.anna)
	moved := r.anna
	moved.PersonID = r.bob.PersonID
	r.startWant(moved, store.HookBusy, 0)
	r.stopWant(moved, store.LinkNotRunning, 0)
	if got, err := r.srv.ChangeByLink(bg, "WB1", moved, store.CurrentChange{}); err != nil || got != store.LinkNotRunning {
		t.Fatalf("change: %q %v", got, err)
	}
	if got, err := r.srv.StopAfterByLink(bg, "WB1", moved, store.CurrentChange{StopAfter: store.Opt[int64]{Set: true}}); err != nil || got != store.LinkNotRunning {
		t.Fatalf("stop-after: %q %v", got, err)
	}
	r.stopWant(r.anna, store.LinkStopped, 1)
}
