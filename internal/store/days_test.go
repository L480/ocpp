package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func daysRule(from, to string, days ...string) Rule {
	return Rule{CardMax: i(16), Schedule: &Schedule{From: from, To: to, Days: days}}
}

// 2026-11-23 is a Monday
func TestScheduleDaysInside(t *testing.T) {
	r := daysRule("22:00", "06:00", "fri")
	for _, c := range []struct {
		at     time.Time
		inside bool
	}{
		{lt(2026, 11, 27, 21, 59), false}, {lt(2026, 11, 27, 22, 0), true}, {lt(2026, 11, 28, 5, 59), true}, // Friday night ends on Saturday
		{lt(2026, 11, 28, 6, 0), false}, {lt(2026, 11, 28, 22, 30), false}, {lt(2026, 11, 26, 23, 0), false}, {lt(2026, 11, 27, 3, 0), false}, // Thursday night is not allowed
	} {
		if got := r.insideSchedule(c.at, berlin); got != c.inside {
			t.Errorf("%s: %v", c.at.In(berlin), got)
		}
	}
	same := daysRule("10:00", "11:00", "mon", "wed")
	for at, want := range map[time.Time]bool{lt(2026, 11, 23, 10, 30): true, lt(2026, 11, 24, 10, 30): false, lt(2026, 11, 25, 10, 59): true, lt(2026, 11, 25, 11, 0): false} {
		if got := same.insideSchedule(at, berlin); got != want {
			t.Errorf("%s: %v", at.In(berlin), got)
		}
	}
}

func TestScheduleOneDayAWeekLooksAWeekAhead(t *testing.T) {
	r := daysRule("10:00", "11:00", "mon")
	now := lt(2026, 11, 23, 11, 0) // just after the window on Monday
	s := r.Segments(now, berlin, 3)
	if len(s) != 3 || s[0].Amps != 0 || !s[1].From.Equal(lt(2026, 11, 30, 10, 0)) || s[1].Amps != 16 || !s[2].From.Equal(lt(2026, 11, 30, 11, 0)) || s[2].Amps != 0 {
		t.Fatalf("%+v", s)
	}
	v := r.View(now, berlin)
	if v.ChangesAt == nil || !v.ChangesAt.Equal(lt(2026, 11, 30, 10, 0)) || v.Limit == nil || *v.Limit != 0 {
		t.Fatalf("%+v", v)
	}
	// Tuesday morning: the window of next Monday is 6 days and a bit ahead
	if v = r.View(lt(2026, 11, 24, 9, 0), berlin); v.ChangesAt == nil || !v.ChangesAt.Equal(lt(2026, 11, 30, 10, 0)) {
		t.Fatalf("%+v", v)
	}
	// during the window the next change is its end
	if v = r.View(lt(2026, 11, 23, 10, 15), berlin); v.ChangesAt == nil || !v.ChangesAt.Equal(lt(2026, 11, 23, 11, 0)) || *v.Limit != 16 {
		t.Fatalf("%+v", v)
	}
}

func TestScheduleDaysOverMidnightSegments(t *testing.T) {
	r := daysRule("22:00", "06:00", "fri", "sat")
	s := r.Segments(lt(2026, 11, 27, 12, 0), berlin, 3) // Friday noon
	want := []time.Time{lt(2026, 11, 27, 12, 0), lt(2026, 11, 27, 22, 0), lt(2026, 11, 28, 6, 0)}
	if len(s) != 3 || !s[1].From.Equal(want[1]) || !s[2].From.Equal(want[2]) || !same2(amps(s), []int64{0, 16, 0}) {
		t.Fatalf("%+v", s) // Friday and Saturday night join into one stretch only if they touch; they do not (06:00 to 22:00 in between)
	}
	s = r.Segments(lt(2026, 11, 28, 3, 0), berlin, 4) // inside the Friday window
	if !same2(amps(s), []int64{16, 0, 16, 0}) || !s[1].From.Equal(lt(2026, 11, 28, 6, 0)) || !s[2].From.Equal(lt(2026, 11, 28, 22, 0)) || !s[3].From.Equal(lt(2026, 11, 29, 6, 0)) {
		t.Fatalf("%+v", s)
	}
}

func same2(a, b []int64) bool { return reflect.DeepEqual(a, b) }

// the wall clock holds across the changes to summer time (2026-03-29) and back (2026-10-25)
func TestScheduleDaysDST(t *testing.T) {
	r := daysRule("02:30", "04:00", "sun") // 02:30 does not exist on 2026-03-29
	s := r.Segments(lt(2026, 3, 27, 12, 0), berlin, 3)
	if len(s) != 3 || !s[1].From.Equal(time.Date(2026, 3, 29, 2, 30, 0, 0, berlin)) || !s[2].From.Equal(lt(2026, 3, 29, 4, 0)) {
		t.Fatalf("%+v", s)
	}
	n := daysRule("22:00", "06:00", "sat")
	s = n.Segments(lt(2026, 3, 28, 23, 0), berlin, 2) // the Saturday night is 7 hours long
	if s[0].Amps != 16 || !s[1].From.Equal(lt(2026, 3, 29, 6, 0)) || s[1].From.Sub(lt(2026, 3, 28, 22, 0)) != 7*time.Hour {
		t.Fatalf("%+v", s)
	}
	s = n.Segments(lt(2026, 10, 24, 23, 0), berlin, 2) // and 9 hours long
	if s[0].Amps != 16 || !s[1].From.Equal(lt(2026, 10, 25, 6, 0)) || s[1].From.Sub(lt(2026, 10, 24, 22, 0)) != 9*time.Hour {
		t.Fatalf("%+v", s)
	}
	if !n.insideSchedule(lt(2026, 10, 25, 5, 59), berlin) || n.insideSchedule(lt(2026, 10, 25, 6, 0), berlin) {
		t.Fatal("end of the long night")
	}
	// the week with the change: the next Saturday window is still a week away
	if v := n.View(lt(2026, 3, 29, 12, 0), berlin); v.ChangesAt == nil || !v.ChangesAt.Equal(lt(2026, 4, 4, 22, 0)) {
		t.Fatalf("%+v", v)
	}
}

func TestScheduleDaysEnforcedAndSkipped(t *testing.T) {
	r := daysRule("10:00", "11:00", "mon")
	at := lt(2026, 11, 25, 12, 0) // Wednesday: closed
	if s := r.Segments(at, berlin, 1); s[0].Amps != 0 {
		t.Fatal("closed")
	}
	r.IgnoreSchedule = true
	if s := r.Segments(at, berlin, 1); s[0].Amps != 16 {
		t.Fatalf("skipped: %+v", s)
	}
	r.Schedule.Enforced = true
	if s := r.Segments(at, berlin, 1); s[0].Amps != 0 {
		t.Fatal("enforced")
	}
}

func TestScheduleDaysValidationAndStorage(t *testing.T) {
	e := newEnv(t)
	id := e.card("04A1B2C3", e.person("Anna"))
	set := func(days []string) error {
		return e.UpdateCard(ctx, id, CardPatch{Schedule: Opt[Schedule]{Set: true, V: &Schedule{From: "22:00", To: "06:00", Days: days}}})
	}
	for name, days := range map[string][]string{"empty": {}, "unknown": {"mon", "funday"}, "twice": {"mon", "mon"}, "case": {"Mon"}} {
		err := set(days)
		if err == nil {
			t.Errorf("%s accepted", name)
		} else if _, ok := err.(*Err); !ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	e.must(set([]string{"sun", "mon", "wed"}))
	if c, _ := e.GetCard(ctx, id); !reflect.DeepEqual(c.Schedule.Days, []string{"mon", "wed", "sun"}) {
		t.Fatalf("%v", c.Schedule.Days) // stored in the order of the week
	}
	e.must(set([]string{"sun", "sat", "fri", "thu", "wed", "tue", "mon"}))
	var raw *string
	e.must(e.r.QueryRow(`SELECT schedule_days FROM cards WHERE id=?`, id).Scan(&raw))
	if c, _ := e.GetCard(ctx, id); c.Schedule.Days != nil || raw != nil {
		t.Fatalf("all seven days must read as every day: %v %v", c.Schedule.Days, raw)
	}
	e.must(set(nil))
	e.must(set([]string{"sat"}))
	e.must(e.UpdateCard(ctx, id, CardPatch{Schedule: Opt[Schedule]{Set: true}}))
	e.must(e.r.QueryRow(`SELECT schedule_days FROM cards WHERE id=?`, id).Scan(&raw))
	if raw != nil {
		t.Fatal("days stay after the schedule is removed")
	}
}

func TestScheduleDaysViewLeavesOutEveryDay(t *testing.T) {
	b, _ := (&Schedule{From: "1", To: "2"}).mask(), 0
	if b != 127 || strings.Contains(string(mustJSON(Schedule{From: "22:00", To: "06:00"})), "days") {
		t.Fatal("days appear without a restriction")
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
