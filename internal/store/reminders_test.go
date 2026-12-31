package store

import (
	"testing"
	"time"
)

func (e *env) conn(n int, status string) {
	e.must(e.SetStatus(ctx, "CP1", StatusIn{Connector: n, Status: status}))
}

func (e *env) sweep() {
	_, err := e.SweepLostStops(ctx)
	e.must(err)
}

// a running session of Anna with 2 kWh on the card AB12
func (e *env) runningCar(wh int64) int64 {
	e.card("AB12", e.person("Anna"))
	o := e.start("AB12", 1000, e.now)
	e.must(e.AddMeterValuesQuick(o.ID, 1000+wh, e.now.Add(time.Minute)))
	return o.ID
}

func (e *env) later(d time.Duration) { e.now = e.now.Add(d) }

func (e *env) latest(typ string) Event {
	l, _ := e.ListEvents(ctx, typ, nil, nil, 10)
	if len(l) == 0 {
		e.t.Fatalf("no %s event", typ)
	}
	return l[0]
}

func TestCarDoneWhileSuspended(t *testing.T) {
	e := newEnv(t)
	id := e.runningCar(2000)
	e.conn(1, "Charging")
	e.later(2 * time.Minute)
	e.conn(1, "SuspendedEV")
	e.later(9 * time.Minute)
	e.sweep()
	if e.events("car.done") != 0 {
		t.Fatal("sent before 10 minutes")
	}
	e.later(time.Minute)
	e.sweep()
	e.sweep()
	e.later(time.Hour)
	e.sweep()
	if e.events("car.done") != 1 {
		t.Fatalf("%d events", e.events("car.done"))
	}
	ev := e.latest("car.done")
	if ev.Person != "Anna" || ev.Session == nil || ev.Session.ID != id || ev.Summary != "Anna's car has finished charging on Garage but is still plugged in." || e.count(`SELECT count(*) FROM events WHERE id=? AND person_id>0`, ev.ID) != 1 {
		t.Fatalf("%+v", ev)
	}
	if want := e.now.Add(-time.Hour).Truncate(time.Second); !ev.OccurredAt.Equal(want) {
		t.Errorf("occurred %s, want %s", ev.OccurredAt, want)
	}
	// the session ends and the connector says Finishing: still the same one
	e.stop(id, 3000, e.now)
	e.conn(1, "Finishing")
	e.later(11 * time.Minute)
	e.sweep()
	if e.events("car.done") != 1 {
		t.Fatalf("announced twice: %d", e.events("car.done"))
	}
}

func TestCarDoneNotWhenThePauseIsOurs(t *testing.T) {
	t.Run("chosen 0", func(t *testing.T) {
		e := newEnv(t)
		id := e.runningCar(2000)
		e.must(e.SaveCurrent(ctx, id, i(0), false))
		e.conn(1, "SuspendedEV")
		e.later(11 * time.Minute)
		e.sweep()
		if e.events("car.done") != 0 {
			t.Fatal("a paused session is not done")
		}
	})
	t.Run("schedule closed", func(t *testing.T) {
		e := newEnv(t)
		e.runningCar(2000) // 13:00 Berlin
		e.must(e.UpdateCard(ctx, e.cardOf("AB12").ID, CardPatch{MaxCurrent: Opt[int64]{Set: true, V: i(16)}, Schedule: Opt[Schedule]{Set: true, V: &Schedule{From: "22:00", To: "06:00"}}}))
		e.conn(1, "SuspendedEV")
		e.later(11 * time.Minute)
		e.sweep()
		if e.events("car.done") != 0 {
			t.Fatal("waiting for the schedule is not done")
		}
	})
	t.Run("schedule opened 5 minutes ago", func(t *testing.T) {
		e := newEnv(t)
		e.runningCar(2000)
		e.conn(1, "SuspendedEV") // 13:00
		e.must(e.UpdateCard(ctx, e.cardOf("AB12").ID, CardPatch{MaxCurrent: Opt[int64]{Set: true, V: i(16)}, Schedule: Opt[Schedule]{Set: true, V: &Schedule{From: "13:05", To: "20:00"}}}))
		e.later(11 * time.Minute) // 13:11: open now, closed 10 minutes ago
		e.sweep()
		if e.events("car.done") != 0 {
			t.Fatal("the pause was ours 10 minutes ago")
		}
		e.later(5 * time.Minute)
		e.sweep()
		if e.events("car.done") != 1 {
			t.Fatal("open for 10 minutes and still suspended: done")
		}
	})
	t.Run("days", func(t *testing.T) {
		e := newEnv(t) // Tuesday
		e.runningCar(2000)
		e.must(e.UpdateCard(ctx, e.cardOf("AB12").ID, CardPatch{MaxCurrent: Opt[int64]{Set: true, V: i(16)}, Schedule: Opt[Schedule]{Set: true, V: &Schedule{From: "00:00", To: "23:59", Days: []string{"sat"}}}}))
		e.conn(1, "SuspendedEV")
		e.later(11 * time.Minute)
		e.sweep()
		if e.events("car.done") != 0 {
			t.Fatal("closed day")
		}
	})
}

func TestCarDoneReasonsNotToSend(t *testing.T) {
	for name, c := range map[string]struct {
		wh      int64
		ignore  bool
		offline bool
		wait    time.Duration
		status  string
	}{
		"below 100 Wh":      {wh: 99, wait: 11 * time.Minute, status: "SuspendedEV"},
		"ignored":           {wh: 2000, ignore: true, wait: 11 * time.Minute, status: "SuspendedEV"},
		"charger offline":   {wh: 2000, offline: true, wait: 11 * time.Minute, status: "SuspendedEV"},
		"older than 2 h":    {wh: 2000, wait: 3 * time.Hour, status: "SuspendedEV"},
		"charging":          {wh: 2000, wait: 11 * time.Minute, status: "Charging"},
		"suspended by EVSE": {wh: 2000, wait: 11 * time.Minute, status: "SuspendedEVSE"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id := e.runningCar(c.wh)
			if c.ignore {
				e.must(e.stopThenIgnore(id))
			}
			e.conn(1, c.status)
			e.Connected = func(string) bool { return !c.offline }
			e.later(c.wait)
			e.sweep()
			if n := e.events("car.done"); n != 0 {
				t.Fatalf("%d events", n)
			}
		})
	}
	// connected again within the window: the event comes
	e := newEnv(t)
	e.runningCar(2000)
	e.conn(1, "SuspendedEV")
	up := false
	e.Connected = func(string) bool { return up }
	e.later(11 * time.Minute)
	e.sweep()
	up = true
	e.later(time.Minute)
	e.sweep()
	if e.events("car.done") != 1 {
		t.Fatal("not sent after reconnecting")
	}
}

func (e *env) stopThenIgnore(id int64) error {
	e.stop(id, 1000+2000, e.now.Add(2*time.Minute))
	return e.ignore(id)
}

func TestCarDoneFinishingAfterTheSessionEnded(t *testing.T) {
	e := newEnv(t)
	o := e.runningCar(1000)
	e.stop(o, 2500, e.now.Add(5*time.Minute))
	e.later(5 * time.Minute)
	e.conn(1, "Finishing")
	e.later(9 * time.Minute)
	e.sweep()
	if e.events("car.done") != 0 {
		t.Fatal("before 10 minutes")
	}
	e.later(time.Minute)
	e.sweep()
	e.sweep()
	if e.events("car.done") != 1 || e.latest("car.done").Session.EnergyWh != 1500 {
		t.Fatalf("%d", e.events("car.done"))
	}
	// a restart in between: the memory is in the database
	st, err := Open(e.dir, e.Loc)
	e.must(err)
	defer st.Close()
	st.Now = e.Now
	if _, err := st.SweepLostStops(ctx); err != nil {
		t.Fatal(err)
	}
	if e.events("car.done") != 1 {
		t.Fatal("announced again after a restart")
	}
}

// The status is about the latest session: an ignored one must not pass it on to the person before.
func TestRemindersNeverGoToThePreviousPerson(t *testing.T) {
	e := newEnv(t)
	o := e.runningCar(2000)
	e.stop(o, 3000, e.now.Add(2*time.Minute))
	e.card("CD34", e.person("Ben"))
	e.later(5 * time.Minute)
	b := e.start("CD34", 3000, e.now)
	e.must(e.AddMeterValuesQuick(b.ID, 6000, e.now.Add(time.Minute)))
	e.stop(b.ID, 6000, e.now.Add(2*time.Minute))
	e.must(e.ignore(b.ID))
	e.later(3 * time.Minute)
	e.conn(1, "Finishing")
	e.later(11 * time.Minute)
	e.sweep()
	e.conn(1, "Available")
	e.later(2 * time.Minute)
	e.sweep()
	if d, f := e.events("car.done"), e.events("charge_point.free"); d != 0 || f != 0 {
		t.Fatalf("%d car.done, %d charge_point.free", d, f)
	}
}

func TestCarDoneNeedsFinishingOrSuspended(t *testing.T) {
	e := newEnv(t)
	o := e.runningCar(1000)
	e.stop(o, 2500, e.now.Add(time.Minute))
	e.conn(1, "Available")
	e.later(20 * time.Minute)
	e.sweep()
	if e.events("car.done") != 0 {
		t.Fatal("unplugged is not still plugged in")
	}
}

func TestChargerFree(t *testing.T) {
	e := newEnv(t)
	o := e.runningCar(2000)
	e.conn(1, "Charging")
	e.later(5 * time.Minute)
	e.stop(o, 3000, e.now)
	e.conn(1, "Finishing")
	e.later(2 * time.Minute)
	e.conn(1, "Available")
	e.later(30 * time.Second)
	e.sweep()
	if e.events("charge_point.free") != 0 {
		t.Fatal("before a minute")
	}
	e.later(40 * time.Second)
	e.sweep()
	e.sweep()
	if e.events("charge_point.free") != 1 {
		t.Fatalf("%d", e.events("charge_point.free"))
	}
	ev := e.latest("charge_point.free")
	if ev.Person != "" || e.count(`SELECT count(*) FROM events WHERE id=? AND person_id=0`, ev.ID) != 1 || ev.Card != "" || ev.Session != nil || ev.Connector != nil || ev.Summary != "Garage is available again." || ev.ChargePoint != "CP1" {
		t.Fatalf("%+v", ev)
	}
	// stays once while Available goes on, also after a restart
	e.later(time.Hour)
	st, err := Open(e.dir, e.Loc)
	e.must(err)
	defer st.Close()
	st.Now = e.Now
	if _, err := st.SweepLostStops(ctx); err != nil {
		t.Fatal(err)
	}
	if e.events("charge_point.free") != 1 {
		t.Fatal("again")
	}
}

func TestChargerFreeNamesTheConnector(t *testing.T) {
	e := newEnv(t)
	o := e.runningCar(2000)
	e.conn(2, "Available")
	e.stop(o, 3000, e.now)
	e.conn(1, "Available")
	e.later(2 * time.Minute)
	e.sweep()
	ev := e.latest("charge_point.free")
	if ev.Connector == nil || *ev.Connector != 1 || ev.Summary != "Garage connector 1 is available again." {
		t.Fatalf("%+v", ev)
	}
}

func TestChargerFreeReasonsNotToSend(t *testing.T) {
	cases := map[string]func(e *env, id int64){
		"still running": func(e *env, id int64) { e.conn(1, "Available") },
		"out of service": func(e *env, id int64) {
			e.must(e.SetOutOfService(ctx, "CP1", true))
			e.stop(id, 3000, e.now)
			e.conn(1, "Available")
		},
		"Available before the end": func(e *env, id int64) {
			e.conn(1, "Available")
			e.later(5 * time.Minute)
			e.stop(id, 3000, e.now) // the stop came late: the connector was free long ago
		},
		"under 100 Wh": func(e *env, id int64) { e.stop(id, 1050, e.now); e.conn(1, "Available") },
		"ignored":      func(e *env, id int64) { e.stop(id, 3000, e.now); e.must(e.ignore(id)); e.conn(1, "Available") },
		"offline": func(e *env, id int64) {
			e.stop(id, 3000, e.now)
			e.conn(1, "Available")
			e.Connected = func(string) bool { return false }
		},
		"older than 2 h": func(e *env, id int64) { e.stop(id, 3000, e.now); e.conn(1, "Available"); e.later(2 * time.Hour) },
		"never a session": func(e *env, id int64) {
			e.stop(id, 3000, e.now)
			e.must(e.ignore(id))
			e.conn(1, "Available")
		},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id := e.runningCar(2000)
			f(e, id)
			e.later(5 * time.Minute)
			e.sweep()
			if n := e.events("charge_point.free"); n != 0 {
				t.Fatalf("%d events", n)
			}
		})
	}
}

// a replay of old sessions after downtime says nothing about now
func TestRemindersStaySilentForReplayedSessions(t *testing.T) {
	e := newEnv(t)
	e.card("AB12", e.person("Anna"))
	old := e.now.Add(-5 * time.Hour)
	o := e.start("AB12", 1000, old)
	e.stop(o.ID, 4000, old.Add(time.Hour))
	e.conn(1, "Finishing")
	e.later(time.Minute)
	e.sweep()
	e.later(20 * time.Minute)
	e.sweep()
	if e.events("car.done") != 1 {
		t.Fatalf("a session that ended 4 hours ago but whose connector became Finishing now: %d", e.events("car.done"))
	}
}
