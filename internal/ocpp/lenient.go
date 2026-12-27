package ocpp

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Wallboxes are sloppy: numbers arrive as strings, ints as floats, timestamps without zone.

// fnum is a number that must not decide silently: OK is false when it is missing, null, not a finite number or absurd.
// Decoding never fails, the message is stored with a review flag instead of being rejected.
type fnum struct {
	V  int64
	OK bool
}

func (f *fnum) UnmarshalJSON(b []byte) error {
	*f = fnum{}
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e15 {
		return nil
	}
	*f = fnum{int64(math.Round(v)), true}
	return nil
}

type fint int64

func (f *fint) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e15 {
		*f = 0
		return nil
	}
	*f = fint(math.Round(v))
	return nil
}

type fstr string

func (f *fstr) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = fstr(s)
		return nil
	}
	if string(b) == "null" {
		return nil
	}
	*f = fstr(b) // numbers and booleans keep their text
	return nil
}

// fbool accepts true/false as boolean or string in any case, 1/0 too; anything else is false.
type fbool bool

func (f *fbool) UnmarshalJSON(b []byte) error {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(string(b)), `"`))
	*f = fbool(s == "true" || s == "1")
	return nil
}

type ftime struct {
	T  time.Time
	OK bool
}

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05", "2006-01-02T15:04Z07:00"}

func parseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// An unparsable timestamp is treated as absent so the message itself is still stored.
func (f *ftime) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	f.T, f.OK = parseTime(s)
	return nil
}

var enumFix = map[string]string{}

func init() {
	for _, v := range []string{"Available", "Preparing", "Charging", "SuspendedEVSE", "SuspendedEV", "Finishing", "Reserved", "Unavailable", "Faulted",
		"EmergencyStop", "EVDisconnected", "HardReset", "Local", "Other", "PowerLoss", "Reboot", "Remote", "SoftReset", "UnlockCommand", "DeAuthorized",
		"Accepted", "Rejected", "Blocked", "Expired", "Invalid", "ConcurrentTx"} {
		enumFix[strings.ToLower(v)] = v
	}
}

// canon maps any letter case of a known enum value to its spec spelling.
func canon(s string) string {
	s = strings.TrimSpace(s)
	if v, ok := enumFix[strings.ToLower(s)]; ok {
		return v
	}
	return s
}

func eq(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }

var idRe = regexp.MustCompile(`^\s*\[\s*\d\s*,\s*"([^"]{1,64})"`)

// sniffID extracts the message id of a frame that is not valid JSON.
func sniffID(b []byte) string {
	if m := idRe.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

func ocppTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }
