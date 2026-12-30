package main

import (
	"encoding/json"
	"testing"
	"time"
)

func prof(tx int, stack int, start time.Time, limits ...int) map[string]any {
	var ps []any
	for i, l := range limits {
		ps = append(ps, map[string]any{"startPeriod": float64(i * 3600), "limit": float64(l)})
	}
	return map[string]any{"connectorId": 1.0, "csChargingProfiles": map[string]any{"chargingProfileId": 1.0, "transactionId": float64(tx), "stackLevel": float64(stack),
		"chargingProfilePurpose": "TxProfile", "chargingProfileKind": "Absolute",
		"chargingSchedule": map[string]any{"startSchedule": start.UTC().Format(time.RFC3339), "chargingRateUnit": "A", "chargingSchedulePeriod": ps}}}
}

func TestProfiles(t *testing.T) {
	w := newWB()
	w.powerW = 11000
	now := time.Now()
	if got := w.setProfile(prof(5, 0, now, 10)); got != "Rejected" { // no transaction
		t.Fatal(got)
	}
	w.sess = &session{txID: 5}
	for name, m := range map[string]map[string]any{
		"other transaction": prof(6, 0, now, 10),
		"stack":             prof(5, 4, now, 10),
		"six periods":       prof(5, 0, now, 1, 2, 3, 4, 5, 6),
	} {
		if got := w.setProfile(m); got != "Rejected" {
			t.Errorf("%s: %s", name, got)
		}
	}
	if got := w.setProfile(prof(5, 3, now.Add(-time.Minute), 10, 0, 16, 6, 8)); got != "Accepted" {
		t.Fatal(got)
	}
	if l, ok := w.limitNow(); !ok || l != 10 {
		t.Fatal(l, ok)
	}
	if p := w.powerNow(); p != 6900 {
		t.Fatalf("%d W", p)
	}
	// a schedule that began two hours ago is in its third period
	w.setProfile(prof(5, 3, now.Add(-2*time.Hour-time.Minute), 10, 0, 16))
	if l, _ := w.limitNow(); l != 16 {
		t.Fatal(l)
	}
	if p := w.powerNow(); p != 11000 { // 16 A x 690 = 11040 W: the charger's own power is lower
		t.Fatalf("%d W", p)
	}
	w.setProfile(prof(5, 3, now.Add(-time.Minute), 0))
	if p := w.powerNow(); p != 0 {
		t.Fatalf("%d W paused", p)
	}
	if w.state()["limit_a"] != int64(0) {
		t.Fatalf("%v", w.state()["limit_a"])
	}
	w.refuseP = true
	if got := w.setProfile(prof(5, 0, now, 10)); got != "Rejected" {
		t.Fatal(got)
	}
	w.refuseP = false
	if got := w.clearProfile(map[string]any{"id": 2.0}); got != "Unknown" {
		t.Fatal(got)
	}
	if got := w.clearProfile(map[string]any{"id": 1.0}); got != "Accepted" {
		t.Fatal(got)
	}
	if w.state()["limit_a"] != nil || w.powerNow() != 11000 {
		t.Fatal("not cleared")
	}
	b, _ := json.Marshal(w.state())
	if len(b) == 0 {
		t.Fatal()
	}
}

func TestConfigKeysAreReadOnly(t *testing.T) {
	w := newWB()
	for _, k := range []string{"ChargeProfileMaxStackLevel", "ChargingScheduleAllowedChargingRateUnit", "ChargingScheduleMaxPeriods", "MaxChargingProfilesInstalled"} {
		if !readonly[k] || w.config[k] == "" {
			t.Errorf("%s", k)
		}
		if got := w.handle("ChangeConfiguration", json.RawMessage(`{"key":"`+k+`","value":"9"}`)); got.(map[string]string)["status"] != "Rejected" {
			t.Errorf("%s: %v", k, got)
		}
	}
}
