package ocpp

import (
	"sort"
	"strings"
)

type Rec struct {
	Key  string `json:"key"`
	Want string `json:"want"`
	Why  string `json:"why"`
}

// Recommended settings are only ever applied on an explicit click.
var Recommended = []Rec{
	{"LocalAuthListEnabled", "true", "Enables the offline card list that this backend keeps up to date."},
	{"LocalAuthorizeOffline", "true", "Known cards can start a session while the backend is unreachable."},
	{"AuthorizationCacheEnabled", "true", "Remembers recently accepted cards as an extra fallback."},
	{"AllowOfflineTxForUnknownId", "false", "Unknown cards must not charge while offline."},
	{"StopTransactionOnInvalidId", "true", "A rejected card ends the session immediately."},
	{"MeterValueSampleInterval", "60", "One reading per minute gives the power curve and a recent meter value."},
	{"MeterValuesSampledData", "Energy.Active.Import.Register,Power.Active.Import", "Energy for billing, power for the curve."},
	{"ClockAlignedDataInterval", "0", "Clock-aligned readings every few seconds only fill the log; sessions use the sample interval above."},
	{"TransactionMessageAttempts", "10", "Start/stop messages are retried often while the backend is unreachable."},
	{"TransactionMessageRetryInterval", "60", "Seconds between those retries."},
}

// Same compares a configuration value with the wanted one: case-insensitive, lists as sets.
func Same(key, a, b string) bool {
	if key == "MeterValuesSampledData" {
		return strings.Join(norm(a), ",") == strings.Join(norm(b), ",")
	}
	return eq(a, b)
}

func norm(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}
