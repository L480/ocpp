package ocpp

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

type hookRig struct {
	*harness
	c      *client
	starts atomic.Int32
	status atomic.Value // answer to RemoteStartTransaction
	delay  atomic.Int64
	anna   int64
	bob    int64
}

func newHookRig(t *testing.T) *hookRig {
	r := newOfflineRig(t)
	r.dial()
	return r
}

func newOfflineRig(t *testing.T) *hookRig {
	r := &hookRig{harness: newHarness(t)}
	r.status.Store("Accepted")
	r.person("Anna", "04A1B2C3")
	r.person("Bob", "04D4E5F6")
	cards, _ := r.st.ListCards(bg, false)
	r.anna, r.bob = cards[0].ID, cards[1].ID
	return r
}

func (r *hookRig) dial() {
	r.c = r.connect("/WB1")
	r.waitOnline("WB1", true)
	r.c.onCall = func(action string, _ json.RawMessage) (any, string) {
		if action != "RemoteStartTransaction" {
			return map[string]any{"status": "NotSupported"}, ""
		}
		r.starts.Add(1)
		time.Sleep(time.Duration(r.delay.Load()))
		if r.status.Load() == "CALLERROR" {
			return nil, "InternalError"
		}
		return map[string]any{"status": r.status.Load()}, ""
	}
}

func (r *hookRig) plug(status string) {
	r.t.Helper()
	if err := r.st.SetStatus(bg, "WB1", store.StatusIn{Connector: 1, Status: status}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *hookRig) start(card int64) string {
	r.t.Helper()
	res, err := r.srv.StartByHook(bg, "WB1", 1, card)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func (r *hookRig) want(card int64, result string, starts int32) {
	r.t.Helper()
	if got := r.start(card); got != result || r.starts.Load() != starts {
		r.t.Fatalf("result %q (want %q), %d commands (want %d)", got, result, r.starts.Load(), starts)
	}
}

func TestHookConnectorStates(t *testing.T) {
	r := newHookRig(t)
	r.want(r.anna, store.HookNotPluggedIn, 0) // no status yet
	for _, s := range []string{"Finishing", "Charging", "Faulted", "Unavailable"} {
		r.plug(s)
		r.want(r.anna, store.HookNotPluggedIn, 0)
	}
	r.plug("Preparing")
	r.want(r.anna, store.HookStarted, 1)
	r.want(r.anna, store.HookAlreadyStarted, 1)
	r.want(r.bob, store.HookBusy, 1)
}

// the EVC04 can stay Available with a car on the cable
func TestHookStartsFromAvailable(t *testing.T) {
	r := newHookRig(t)
	r.plug("Available")
	r.want(r.anna, store.HookStarted, 1)
	r.want(r.anna, store.HookAlreadyStarted, 1)
}

func TestHookRunningSession(t *testing.T) {
	r := newHookRig(t)
	r.plug("Preparing")
	_, err := r.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 1, UID: "04a1b2c3", MeterStart: 0, TS: time.Now(), HasTS: true})
	if err != nil {
		t.Fatal(err)
	}
	r.want(r.anna, store.HookAlreadyStarted, 0)
	r.want(r.bob, store.HookBusy, 0)
}

func TestHookRejectedAndErrors(t *testing.T) {
	r := newHookRig(t)
	r.plug("Preparing")
	r.status.Store("Rejected")
	r.want(r.anna, store.HookRejected, 1)
	r.status.Store("CALLERROR")
	r.want(r.anna, store.HookRejected, 2)
	r.status.Store("Accepted")
	r.srv.CallTimeout = 200 * time.Millisecond
	r.delay.Store(int64(400 * time.Millisecond))
	r.want(r.anna, store.HookOffline, 3)
	r.delay.Store(0)
	time.Sleep(300 * time.Millisecond)   // the simulated charger is still busy with the late command
	r.want(r.anna, store.HookStarted, 4) // nothing was remembered by the failures
}

func TestHookOfflineThenConnect(t *testing.T) {
	r := newOfflineRig(t)
	r.want(r.anna, store.HookOffline, 0)
	r.dial()
	r.plug("Preparing")
	time.Sleep(200 * time.Millisecond)
	if r.starts.Load() != 0 {
		t.Fatal("a refused call started a charge later")
	}
}

func TestHookParallelSendsOne(t *testing.T) {
	r := newHookRig(t)
	r.plug("Preparing")
	r.delay.Store(int64(100 * time.Millisecond))
	var mu sync.Mutex
	got := map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := r.srv.StartByHook(bg, "WB1", 1, r.anna)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			got[res]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if got[store.HookStarted] != 1 || got[store.HookAlreadyStarted] != 19 || r.starts.Load() != 1 {
		t.Fatalf("%v, %d commands", got, r.starts.Load())
	}
}

func TestHookRefusedCardsSendNothing(t *testing.T) {
	r := newHookRig(t)
	r.plug("Preparing")
	past := "2020-01-02"
	blocked, expired := "blocked", "active"
	check := func(name string, patch func()) {
		patch()
		if got := r.start(r.anna); got != store.HookCardRefused || r.starts.Load() != 0 {
			t.Fatalf("%s: %q, %d commands", name, got, r.starts.Load())
		}
	}
	check("blocked", func() { _ = r.st.UpdateCard(bg, r.anna, store.CardPatch{Status: &blocked}) })
	check("expired", func() {
		_ = r.st.UpdateCard(bg, r.anna, store.CardPatch{Status: &expired, ValidUntil: store.Opt[string]{Set: true, V: &past}})
	})
	_ = r.st.UpdateCard(bg, r.anna, store.CardPatch{ValidUntil: store.Opt[string]{Set: true}})
	check("limit", func() {
		now := time.Now()
		o, err := r.st.StartSession(bg, store.StartIn{CP: "WB1", Connector: 2, UID: "04A1B2C3", MeterStart: 0, TS: now.Add(-time.Hour), HasTS: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.st.StopSession(bg, store.StopIn{CP: "WB1", TxID: o.ID, MeterStop: 5000, TS: now.Add(-time.Minute), HasTS: true}); err != nil {
			t.Fatal(err)
		}
		lim := int64(1000)
		cards, _ := r.st.ListCards(bg, false)
		if err := r.st.UpdatePerson(bg, cards[0].PersonID, store.PersonPatch{MonthlyLimitWh: store.Opt[int64]{Set: true, V: &lim}}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestHookHoldOver(t *testing.T) {
	r := newHookRig(t)
	r.srv.HookHold = 150 * time.Millisecond
	r.plug("Preparing")
	r.want(r.anna, store.HookStarted, 1)
	r.want(r.bob, store.HookBusy, 1)
	time.Sleep(200 * time.Millisecond)
	r.want(r.bob, store.HookStarted, 2)
}

func TestHookCancelledCallerStillRemembered(t *testing.T) {
	r := newHookRig(t)
	r.plug("Preparing")
	r.delay.Store(int64(300 * time.Millisecond))
	ctx, cancel := context.WithCancel(bg)
	time.AfterFunc(50*time.Millisecond, cancel)
	res, err := r.srv.StartByHook(ctx, "WB1", 1, r.anna)
	if err != nil || res != store.HookStarted {
		t.Fatalf("%q %v", res, err)
	}
	r.want(r.anna, store.HookAlreadyStarted, 1)
	// a caller that gives up while waiting for the gate sends nothing
	r.srv.gate(connKey{"WB1", 1}).ch <- struct{}{}
	ctx2, cancel2 := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel2()
	if _, err := r.srv.StartByHook(ctx2, "WB1", 1, r.anna); err != context.DeadlineExceeded {
		t.Fatalf("%v", err)
	}
}
