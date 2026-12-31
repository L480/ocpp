package notify

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/L480/plugkeeper/internal/store"
)

// R10: Retry-After is honoured up to the rest of the delivery's life; beyond it the delivery fails at once, saying why
func TestRetryAfterWithinAndBeyondTheLifetime(t *testing.T) {
	for _, tc := range []struct {
		after  string
		failed bool
	}{{"7200", false}, {"172800", true}} {
		e := newEnv(t)
		h := newHook(t)
		h.code = func(int) int { return 429 }
		h.hdr = http.Header{"Retry-After": {tc.after}}
		id := e.channel(store.Channel{Name: "slow", Type: "webhook", Events: []string{"charge_point.online"}, Config: store.ChannelConfig{URL: h.srv.URL}})
		e.must(e.st.NoteOffline(bg, "WB1", 15))
		e.must(e.st.NoteOnline(bg, "WB1"))
		e.svc.Dispatch(bg)
		e.svc.Work()
		l, _ := e.st.ListDeliveries(bg, store.DeliveryFilter{ChannelID: id})
		if len(l) != 1 {
			t.Fatalf("%+v", l)
		}
		d := l[0]
		switch {
		case tc.failed && (d.State != "failed" || !strings.Contains(d.LastError, "longer than the delivery lives")):
			t.Fatalf("%+v", d)
		case !tc.failed && (d.State != "pending" || d.NextAttemptAt.Sub(e.now) < 2*time.Hour-time.Second):
			t.Fatalf("an hour was the limit before: %+v", d)
		}
	}
}

// the reminder about a car belongs to its person, the one about a free charger to nobody
func TestPersonFilterAndReminders(t *testing.T) {
	if !aboutPerson("car.done") || aboutPerson("charge_point.free") {
		t.Fatal("car.done is about a person, charge_point.free is not")
	}
}
