package store

import (
	"testing"
	"time"
)

func i(v int64) *int64 { return &v }

var berlin, _ = time.LoadLocation("Europe/Berlin")

func lt(y int, m time.Month, d, h, min int) time.Time {
	return time.Date(y, m, d, h, min, 0, 0, berlin).UTC()
}

func amps(s []Segment) []int64 {
	var o []int64
	for _, x := range s {
		o = append(o, x.Amps)
	}
	return o
}

func same(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if a[k] != b[k] {
			return false
		}
	}
	return true
}

func eqp(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func TestRuleHighestDefaultWanted(t *testing.T) {
	for _, c := range []struct {
		r       Rule
		highest int64
		def     *int64
		wanted  *int64
	}{
		{Rule{}, 32, nil, nil},
		{Rule{ChargerMax: i(16)}, 16, i(16), i(16)},
		{Rule{CardMax: i(63)}, 32, i(32), i(32)},
		{Rule{CardMax: i(16), CardDefault: i(10)}, 16, i(10), i(10)},
		{Rule{CardMax: i(16), ChargerMax: i(13), CardDefault: i(14)}, 13, i(13), i(13)},
		{Rule{CardMax: i(16), Chosen: i(12)}, 16, i(16), i(12)},
		{Rule{CardMax: i(10), Chosen: i(16)}, 10, i(10), i(10)}, // a maximum that was lowered later wins
		{Rule{Chosen: i(0), CardMax: i(16)}, 16, i(16), i(0)},
	} {
		if c.r.Highest() != c.highest || !eqp(c.r.Default(), c.def) || !eqp(c.r.Wanted(), c.wanted) {
			t.Errorf("%+v: %d %v %v", c.r, c.r.Highest(), c.r.Default(), c.r.Wanted())
		}
	}
}

func TestCheckChosen(t *testing.T) {
	r := Rule{CardMax: i(16)}
	for _, v := range []int64{0, 6, 16} {
		if err := r.CheckChosen(v); err != nil {
			t.Errorf("%d: %v", v, err)
		}
	}
	for v, msg := range map[int64]string{17: "At most 16 A with this card", 5: "The current must be 0 (pause) or between 6 and 16 A", -1: "The current must be 0 (pause) or between 6 and 16 A", 81: "The current must be 0 (pause) or between 6 and 16 A"} {
		if err := r.CheckChosen(v); err == nil || err.Error() != msg {
			t.Errorf("%d: %v", v, err)
		}
	}
	if err := (Rule{ChargerMax: i(10), CardMax: i(16)}).CheckChosen(11); err == nil || err.Error() != "At most 10 A on this charger" {
		t.Error(err)
	}
	if err := (Rule{}).CheckChosen(33); err == nil || err.Error() != "At most 32 A" {
		t.Error(err)
	}
}

func TestSegments(t *testing.T) {
	night := &Schedule{"22:00", "06:00"}
	day := &Schedule{"08:00", "12:00"}
	r := Rule{CardMax: i(16), CardDefault: i(10), Schedule: night}

	// crossing midnight, inside
	s := r.Segments(lt(2026, 11, 25, 23, 0), berlin, 3)
	if !same(amps(s), []int64{10, 0, 10}) || !s[1].From.Equal(lt(2026, 11, 26, 6, 0)) || !s[2].From.Equal(lt(2026, 11, 26, 22, 0)) {
		t.Fatalf("%+v", s)
	}
	// crossing midnight, after midnight
	s = r.Segments(lt(2026, 11, 26, 3, 0), berlin, 3)
	if !same(amps(s), []int64{10, 0, 10}) || !s[1].From.Equal(lt(2026, 11, 26, 6, 0)) {
		t.Fatalf("%+v", s)
	}
	// outside: paused until the hours start
	s = r.Segments(lt(2026, 11, 26, 12, 0), berlin, 3)
	if !same(amps(s), []int64{0, 10, 0}) || !s[1].From.Equal(lt(2026, 11, 26, 22, 0)) {
		t.Fatalf("%+v", s)
	}
	// not crossing midnight
	s = Rule{CardMax: i(16), Schedule: day}.Segments(lt(2026, 11, 26, 9, 0), berlin, 3)
	if !same(amps(s), []int64{16, 0, 16}) || !s[1].From.Equal(lt(2026, 11, 26, 12, 0)) || !s[2].From.Equal(lt(2026, 11, 27, 8, 0)) {
		t.Fatalf("%+v", s)
	}
	// without any wanted current the profile needs a number: the highest
	s = Rule{Schedule: day}.Segments(lt(2026, 11, 26, 9, 0), berlin, 3)
	if !same(amps(s), []int64{32, 0, 32}) {
		t.Fatalf("%+v", s)
	}
	// exactly on a boundary: the hours have started / ended already
	if s = r.Segments(lt(2026, 11, 26, 22, 0), berlin, 2); s[0].Amps != 10 || !s[1].From.Equal(lt(2026, 11, 27, 6, 0)) {
		t.Fatalf("%+v", s)
	}
	if s = r.Segments(lt(2026, 11, 26, 6, 0), berlin, 2); s[0].Amps != 0 || !s[1].From.Equal(lt(2026, 11, 26, 22, 0)) {
		t.Fatalf("%+v", s)
	}
	// at most n
	if s = r.Segments(lt(2026, 11, 26, 12, 0), berlin, 2); len(s) != 2 {
		t.Fatalf("%+v", s)
	}
	if s = r.Segments(lt(2026, 11, 26, 12, 0), berlin, 0); len(s) != 1 {
		t.Fatalf("%+v", s)
	}
	// ignore_schedule: exactly one segment
	q := r
	q.IgnoreSchedule = true
	if s = q.Segments(lt(2026, 11, 26, 12, 0), berlin, 5); !same(amps(s), []int64{10}) {
		t.Fatalf("%+v", s)
	}
	// chosen 0 pauses all day, chosen above a lowered maximum is capped
	q = r
	q.Chosen = i(0)
	if s = q.Segments(lt(2026, 11, 26, 23, 0), berlin, 5); !same(amps(s), []int64{0}) {
		t.Fatalf("%+v", s)
	}
	q = r
	q.Chosen, q.CardMax = i(16), i(12)
	if s = q.Segments(lt(2026, 11, 26, 23, 0), berlin, 5); s[0].Amps != 12 {
		t.Fatalf("%+v", s)
	}
	// no wanted current and no hours: nothing
	if s = (Rule{}).Segments(lt(2026, 11, 26, 23, 0), berlin, 5); s != nil {
		t.Fatalf("%+v", s)
	}
}

// the night of the change to summer time has 23 hours, the one back to winter time 25: the boundaries stay at the local wall clock
func TestSegmentsDST(t *testing.T) {
	r := Rule{CardMax: i(16), Schedule: &Schedule{"22:00", "06:00"}}
	s := r.Segments(lt(2026, 3, 28, 23, 0), berlin, 3)
	if !same(amps(s), []int64{16, 0, 16}) || !s[1].From.Equal(time.Date(2026, 3, 29, 4, 0, 0, 0, time.UTC)) || !s[2].From.Equal(time.Date(2026, 3, 29, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", s)
	}
	s = r.Segments(lt(2026, 10, 24, 23, 0), berlin, 3)
	if !same(amps(s), []int64{16, 0, 16}) || !s[1].From.Equal(time.Date(2026, 10, 25, 5, 0, 0, 0, time.UTC)) || !s[2].From.Equal(time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", s)
	}
}

func TestCurrentView(t *testing.T) {
	r := Rule{CardMax: i(16), CardDefault: i(10), Schedule: &Schedule{"22:00", "06:00"}}
	c := r.View(lt(2026, 11, 26, 3, 0), berlin)
	if c.Limit == nil || *c.Limit != 10 || *c.Default != 10 || c.Highest != 16 || c.ChangesAt == nil || !c.ChangesAt.Equal(lt(2026, 11, 26, 6, 0)) || c.Chosen != nil {
		t.Fatalf("%+v", c)
	}
	r.IgnoreSchedule = true
	if c = r.View(lt(2026, 11, 26, 12, 0), berlin); *c.Limit != 10 || c.ChangesAt != nil || !c.IgnoreSchedule {
		t.Fatalf("%+v", c)
	}
	if c = (Rule{}).View(lt(2026, 11, 26, 12, 0), berlin); c.Limit != nil || c.Highest != 32 || c.Default != nil {
		t.Fatalf("%+v", c)
	}
}

func TestApplyChange(t *testing.T) {
	r := Rule{CardMax: i(16), Chosen: i(12)}
	var ch CurrentChange
	if !ch.Empty() {
		t.Fatal("empty")
	}
	ch.Chosen.Set = true // null: back to the default
	if q, err := r.Apply(ch); err != nil || q.Chosen != nil {
		t.Fatalf("%+v %v", q, err)
	}
	ch.Chosen.V = i(20)
	if _, err := r.Apply(ch); err == nil {
		t.Fatal("above the maximum")
	}
	ch.Chosen.V = i(8)
	tr := true
	ch.IgnoreSchedule = &tr
	if q, err := r.Apply(ch); err != nil || *q.Chosen != 8 || !q.IgnoreSchedule {
		t.Fatalf("%+v %v", q, err)
	}
}

func TestHoursCheck(t *testing.T) {
	for _, h := range []Schedule{{"22:00", "06:00"}, {"00:00", "23:59"}} {
		if err := h.Check(); err != nil {
			t.Errorf("%+v: %v", h, err)
		}
	}
	for _, h := range []Schedule{{"22:00", "22:00"}, {"", "06:00"}, {"24:00", "06:00"}, {"22:0", "06:00"}, {"22:00", "6:00"}} {
		if err := h.Check(); err == nil {
			t.Errorf("%+v accepted", h)
		}
	}
}

func TestCardAndChargerCurrentFields(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	id := e.card("04A1B2C3", p)
	c, _ := e.GetCard(ctx, id)
	if c.MaxCurrent != nil || c.DefaultCurrent != nil || c.Schedule != nil {
		t.Fatalf("%+v", c)
	}
	var cp CardPatch
	cp.MaxCurrent = Opt[int64]{Set: true, V: i(16)}
	cp.DefaultCurrent = Opt[int64]{Set: true, V: i(10)}
	cp.Schedule = Opt[Schedule]{Set: true, V: &Schedule{"22:00", "06:00"}}
	e.must(e.UpdateCard(ctx, id, cp))
	c, _ = e.GetCard(ctx, id)
	if *c.MaxCurrent != 16 || *c.DefaultCurrent != 10 || c.Schedule == nil || c.Schedule.From != "22:00" || c.Schedule.To != "06:00" {
		t.Fatalf("%+v", c)
	}
	// validated against the stored other value when only one is sent
	if err := e.UpdateCard(ctx, id, CardPatch{MaxCurrent: Opt[int64]{Set: true, V: i(8)}}); err == nil {
		t.Fatal("maximum below the stored default")
	}
	if err := e.UpdateCard(ctx, id, CardPatch{DefaultCurrent: Opt[int64]{Set: true, V: i(20)}}); err == nil {
		t.Fatal("default above the stored maximum")
	}
	for _, bad := range []CardPatch{
		{MaxCurrent: Opt[int64]{Set: true, V: i(5)}}, {MaxCurrent: Opt[int64]{Set: true, V: i(81)}}, {DefaultCurrent: Opt[int64]{Set: true, V: i(5)}},
		{Schedule: Opt[Schedule]{Set: true, V: &Schedule{"22:00", "22:00"}}},
	} {
		if err := e.UpdateCard(ctx, id, bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	c, _ = e.GetCard(ctx, id)
	if *c.MaxCurrent != 16 || c.Schedule == nil {
		t.Fatalf("a refused patch changed the card: %+v", c)
	}
	// null removes
	e.must(e.UpdateCard(ctx, id, CardPatch{DefaultCurrent: Opt[int64]{Set: true}, Schedule: Opt[Schedule]{Set: true}, MaxCurrent: Opt[int64]{Set: true}}))
	if c, _ = e.GetCard(ctx, id); c.MaxCurrent != nil || c.DefaultCurrent != nil || c.Schedule != nil {
		t.Fatalf("%+v", c)
	}
	// the charger
	e.must(e.UpdateCP(ctx, "CP1", CPPatch{MaxCurrent: Opt[int64]{Set: true, V: i(16)}}))
	if x, _ := e.GetCP(ctx, "CP1"); x.MaxCurrent == nil || *x.MaxCurrent != 16 {
		t.Fatalf("%+v", x)
	}
	if err := e.UpdateCP(ctx, "CP1", CPPatch{MaxCurrent: Opt[int64]{Set: true, V: i(5)}}); err == nil {
		t.Fatal("5 A")
	}
	e.must(e.UpdateCP(ctx, "CP1", CPPatch{MaxCurrent: Opt[int64]{Set: true}}))
	if x, _ := e.GetCP(ctx, "CP1"); x.MaxCurrent != nil {
		t.Fatalf("%+v", x)
	}
}

func TestCurrentJobsAndSessionCurrent(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	id := e.card("04A1B2C3", p)
	e.must(e.UpdateCard(ctx, id, CardPatch{MaxCurrent: Opt[int64]{Set: true, V: i(16)}, Schedule: Opt[Schedule]{Set: true, V: &Schedule{"22:00", "06:00"}}}))
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "04A1B2C3", MeterStart: 0, TS: e.now, HasTS: true})
	e.must(err)
	jobs, err := e.CurrentJobs(ctx, "CP1")
	e.must(err)
	if len(jobs) != 1 || jobs[0].SessionID != o.ID || *jobs[0].Rule.CardMax != 16 || jobs[0].Rule.Chosen != nil || jobs[0].Sent {
		t.Fatalf("%+v", jobs)
	}
	e.must(e.SaveCurrent(ctx, o.ID, i(8), true))
	e.must(e.SetSent(ctx, o.ID, true))
	e.must(e.SaveCurrent(ctx, o.ID, i(9), true)) // keeps sent
	j, _ := e.CurrentJob(ctx, o.ID)
	if *j.Rule.Chosen != 9 || !j.Rule.IgnoreSchedule || !j.Sent {
		t.Fatalf("%+v", j)
	}
	r, err := e.RuleFor(ctx, "CP1", "04a1b2c3")
	if err != nil || *r.CardMax != 16 || r.Chosen != nil {
		t.Fatalf("%+v %v", r, err)
	}
	x, ok := e.RunningSession(ctx, "CP1", 1)
	if !ok || x.Current == nil || x.Current.Limit == nil || *x.Current.Limit != 9 {
		t.Fatalf("%+v", x.Current)
	}
	d, _ := e.SessionDetail(ctx, o.ID)
	if d.Current == nil {
		t.Fatal("detail without current")
	}
	e.now = e.now.Add(time.Hour)
	e.must(e.StopSession(ctx, StopIn{CP: "CP1", TxID: o.ID, MeterStop: 100, TS: e.now, HasTS: true}))
	d, _ = e.SessionDetail(ctx, o.ID)
	if d.Current != nil {
		t.Fatal("a finished session has no current")
	}
	if jobs, _ = e.CurrentJobs(ctx, "CP1"); len(jobs) != 0 {
		t.Fatalf("%+v", jobs)
	}
}

func TestPhaseStorage(t *testing.T) {
	e := newEnv(t)
	p := e.person("Anna")
	e.card("04A1B2C3", p)
	o, err := e.StartSession(ctx, StartIn{CP: "CP1", Connector: 1, UID: "04A1B2C3", MeterStart: 0, TS: e.now, HasTS: true})
	e.must(err)
	t0 := e.now.Add(time.Minute)
	e.now = t0.Add(time.Second)
	wh, w := int64(100), int64(3700)
	add := func(s Sample) {
		_, err := e.AddMeterValues(ctx, MeterIn{CP: "CP1", Connector: 1, TxID: o.ID, HasTx: true, Samples: []Sample{s}})
		e.must(err)
	}
	// phase values alone never create a reading
	add(Sample{TS: t0, HasTS: true, CurrentMA: [3]*int64{i(16000), nil, nil}})
	d, _ := e.SessionDetail(ctx, o.ID)
	if len(d.Meter) != 0 || len(d.Phases) != 0 {
		t.Fatalf("%+v", d.Meter)
	}
	add(Sample{TS: t0, HasTS: true, EnergyWh: &wh, PowerW: &w})
	before, _ := e.SessionDetail(ctx, o.ID)
	var recv string
	e.r.QueryRow(`SELECT received_at FROM meter_values WHERE session_id=?`, o.ID).Scan(&recv)
	e.now = e.now.Add(time.Minute)
	// ... but complete one that is there, whenever they arrive
	add(Sample{TS: t0, HasTS: true, CurrentMA: [3]*int64{i(16100), i(16200), nil}, VoltageMV: [3]*int64{i(229000), i(230000), nil}})
	add(Sample{TS: t0, HasTS: true, CurrentMA: [3]*int64{nil, nil, i(100)}}) // COALESCE keeps the others
	after, _ := e.SessionDetail(ctx, o.ID)
	if after.Version != before.Version {
		t.Fatal("phase values changed the version")
	}
	var recv2 string
	e.r.QueryRow(`SELECT received_at FROM meter_values WHERE session_id=?`, o.ID).Scan(&recv2)
	if recv != recv2 {
		t.Fatalf("received_at %s -> %s", recv, recv2)
	}
	m := after.Meter[0]
	if len(m.CurrentMA) != 3 || *m.CurrentMA[0] != 16100 || *m.CurrentMA[1] != 16200 || *m.CurrentMA[2] != 100 || *m.VoltageMV[0] != 229000 || m.VoltageMV[2] != nil {
		t.Fatalf("%+v", m)
	}
	if len(after.Phases) != 3 || after.Phases[0].Phase != "L1" || *after.Phases[1].CurrentMA != 16200 || after.Phases[2].VoltageMV != nil {
		t.Fatalf("%+v", after.Phases)
	}
	// with the reading in one message
	t1 := t0.Add(time.Minute)
	wh2 := int64(200)
	add(Sample{TS: t1, HasTS: true, EnergyWh: &wh2, CurrentMA: [3]*int64{i(1000), nil, nil}})
	after, _ = e.SessionDetail(ctx, o.ID)
	if len(after.Meter) != 2 || *after.Meter[1].CurrentMA[0] != 1000 || after.Meter[1].CurrentMA[1] != nil {
		t.Fatalf("%+v", after.Meter)
	}
	if after.Meter[0].EnergyWh != 100 {
		t.Fatal("energy changed")
	}
}

func TestMigrationFromV3KeepsData(t *testing.T) {
	dir := t.TempDir()
	all := migrations
	migrations = all[:3]
	s, err := Open(dir, berlin)
	migrations = all
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	for _, q := range []string{
		`INSERT INTO people(id,name,created_at) VALUES(1,'Anna','2025-01-01T00:00:00Z')`,
		`INSERT INTO cards(id,uid,kind,person_id,created_at) VALUES(1,'04A1B2C3','rfid',1,'2025-01-01T00:00:00Z')`,
		`INSERT INTO card_owners(uid,person_id,from_at) VALUES('04A1B2C3',1,'2025-01-01T00:00:00Z')`,
		`INSERT INTO charge_points(id,name,created_at) VALUES('WB1','Garage','2025-01-01T00:00:00Z')`,
		`INSERT INTO sessions(id,cp_id,connector_id,uid,start_at,received_at,started_at,changed_at) VALUES(5,'WB1',1,'04A1B2C3','2026-03-10T11:00:00Z','2026-03-10T11:00:00Z','2026-03-10T11:00:00Z','2026-03-10T11:00:00Z')`,
		`INSERT INTO meter_values(session_id,ts,energy_wh,power_w,received_at) VALUES(5,'2026-03-10T11:30:00Z',500,3000,'2026-03-10T11:30:01Z')`,
	} {
		if _, err := s.w.Exec(q); err != nil {
			t.Fatal(err, q)
		}
	}
	var v int
	s.w.QueryRow("PRAGMA user_version").Scan(&v)
	if v != 3 {
		t.Fatalf("user_version %d", v)
	}
	s.Close()
	s, err = Open(dir, berlin)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Now = func() time.Time { return now }
	s.w.QueryRow("PRAGMA user_version").Scan(&v)
	if v != len(migrations) {
		t.Fatalf("user_version %d", v)
	}
	c, err := s.GetCard(ctx, 1)
	if err != nil || c.UID != "04A1B2C3" || c.MaxCurrent != nil || c.DefaultCurrent != nil || c.Schedule != nil {
		t.Fatalf("%+v %v", c, err)
	}
	cp, err := s.GetCP(ctx, "WB1")
	if err != nil || cp.MaxCurrent != nil {
		t.Fatalf("%+v %v", cp, err)
	}
	d, err := s.SessionDetail(ctx, 5)
	if err != nil || len(d.Meter) != 1 || d.Meter[0].EnergyWh != 500 || *d.Meter[0].PowerW != 3000 || d.Meter[0].CurrentMA != nil || d.Phases != nil {
		t.Fatalf("%+v %v", d.Meter, err)
	}
	// the new columns are usable on the old rows
	if err := s.UpdateCard(ctx, 1, CardPatch{MaxCurrent: Opt[int64]{Set: true, V: i(16)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCurrent(ctx, 5, i(10), false); err != nil {
		t.Fatal(err)
	}
}
