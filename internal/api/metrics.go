package api

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/L480/plugkeeper/internal/store"
)

// esc escapes a label value for the Prometheus text format.
func esc(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

type family struct {
	help, typ string
	samples   []string
}

type exposition struct {
	names []string
	fam   map[string]*family
}

func (e *exposition) add(name, help, typ string, kv []string, value any) {
	if e.fam == nil {
		e.fam = map[string]*family{}
	}
	f := e.fam[name]
	if f == nil {
		f = &family{help: help, typ: typ}
		e.fam[name], e.names = f, append(e.names, name)
	}
	var l []string
	for i := 0; i+1 < len(kv); i += 2 {
		l = append(l, kv[i]+`="`+esc(kv[i+1])+`"`)
	}
	lab := ""
	if len(l) > 0 {
		lab = "{" + strings.Join(l, ",") + "}"
	}
	f.samples = append(f.samples, fmt.Sprintf("%s%s %v", name, lab, value))
}

func (e *exposition) String() string {
	var b strings.Builder
	for _, n := range e.names {
		f := e.fam[n]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", n, f.help, n, f.typ)
		sort.Strings(f.samples)
		for _, s := range f.samples {
			b.WriteString(s + "\n")
		}
	}
	return b.String()
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	out, err := s.buildMetrics(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(out))
}

// buildMetrics renders Prometheus text by hand; card UIDs never appear as labels.
func (s *Server) buildMetrics(r *http.Request) (string, error) {
	ctx := r.Context()
	var e exposition
	e.add("plugkeeper_build_info", "Build information.", "gauge", []string{"version", s.Version}, 1)
	cps, err := s.St.ListCPs(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range cps {
		cp := []string{"charge_point", c.ID}
		on := 0
		if s.WB.Online(c.ID) {
			on = 1
		}
		e.add("plugkeeper_charge_point_connected", "1 while the charge point has an open OCPP connection.", "gauge", cp, on)
		if c.LastSeenAt != nil {
			e.add("plugkeeper_charge_point_last_seen_timestamp_seconds", "Unix time of the last message, ping answer or disconnect.", "gauge", cp, c.LastSeenAt.Unix())
		}
		for _, k := range c.Connectors {
			kv := append(append([]string{}, cp...), "connector", fmt.Sprint(k.ID))
			e.add("plugkeeper_connector_status", "1 for the current OCPP status of a connector.", "gauge", append(append([]string{}, kv...), "status", k.Status), 1)
			if k.ErrorCode != "" && k.ErrorCode != "NoError" {
				e.add("plugkeeper_connector_error", "1 while a connector reports an error code.", "gauge", append(append([]string{}, kv...), "error_code", k.ErrorCode), 1)
			}
			if k.ID == 0 {
				continue
			}
			x, ok := s.St.RunningSession(ctx, c.ID, k.ID)
			active := 0
			if ok {
				active = 1
			}
			e.add("plugkeeper_session_active", "1 while a charging session runs on the connector.", "gauge", kv, active)
			if ok {
				var p int64
				if x.PowerW != nil {
					p = *x.PowerW
				}
				e.add("plugkeeper_session_power_watts", "Current power of the running session.", "gauge", kv, p)
				e.add("plugkeeper_session_energy_wh", "Energy of the running session so far.", "gauge", kv, x.EnergyWh)
				if x.Current != nil && x.Current.Limit != nil {
					applied := 0
					if s.WB.CurrentState(c.ID, x.ID) == "applied" {
						applied = 1
					}
					e.add("plugkeeper_session_current_limit_amperes", "What the car may draw now, 0 = paused; absent without a limit.", "gauge", kv, *x.Current.Limit)
					e.add("plugkeeper_session_current_limit_applied", "1 when the charger has accepted the limit and reports no higher one.", "gauge", kv, applied)
				}
				for _, p := range x.Phases {
					pk := append(append([]string{}, kv...), "phase", p.Phase)
					if p.CurrentMA != nil {
						e.add("plugkeeper_session_phase_current_amperes", "Current of one phase of the running session, last reading.", "gauge", pk, float64(*p.CurrentMA)/1000)
					}
					if p.VoltageMV != nil {
						e.add("plugkeeper_session_phase_voltage_volts", "Voltage of one phase of the running session, last reading.", "gauge", pk, float64(*p.VoltageMV)/1000)
					}
				}
			}
		}
	}
	people, err := s.St.ListPeople(ctx, true) // archived people stay so that the counters never drop
	if err != nil {
		return "", err
	}
	names := map[int64]string{}
	energy, count := map[string]int64{"": 0}, map[string]int64{"": 0}
	for _, p := range people {
		names[p.ID] = p.Name
		energy[p.Name], count[p.Name] = 0, 0
	}
	all, err := s.St.All(ctx, store.SessionFilter{})
	if err != nil {
		return "", err
	}
	gaps := map[string]int64{}
	review, late := 0, 0
	for _, x := range all {
		if x.Billed && x.LateEnergyWh != nil {
			late++
		}
		if rv, _, _ := x.Attention(); rv {
			review++
		}
		if x.GapBeforeWh != nil { // a counter of everything that flowed, billed or not
			gaps[x.CP] += *x.GapBeforeWh
		}
		if x.State != "active" && !x.Ignored { // finished, as billing sees it
			n := ""
			if x.PersonID != nil {
				n = names[*x.PersonID]
			}
			energy[n] += x.EnergyWh
			count[n]++
		}
	}
	for n, v := range energy {
		e.add("plugkeeper_energy_wh_total", "Energy of completed sessions.", "counter", []string{"person", n}, v)
		e.add("plugkeeper_sessions_total", "Number of completed sessions.", "counter", []string{"person", n}, count[n])
	}
	e.add("plugkeeper_sessions_late_energy", "Billed sessions whose energy changed after billing.", "gauge", nil, late)
	e.add("plugkeeper_sessions_needs_review", "Sessions that need a manual check.", "gauge", nil, review)
	for _, c := range cps {
		e.add("plugkeeper_unattributed_energy_wh_total", "Energy that flowed without a session (detected meter gaps).", "counter", []string{"charge_point", c.ID}, gaps[c.ID])
	}
	e.add("plugkeeper_rejected_cards_total", "Presentations of rejected cards.", "counter", nil, s.St.RejectedCount(ctx))
	calls, err := s.St.HookCalls(ctx)
	if err != nil {
		return "", err
	}
	for _, res := range store.HookResults {
		e.add("plugkeeper_start_hook_calls_total", "Authenticated start hook calls by result.", "counter", []string{"result", res}, calls[res])
	}
	if s.Notify != nil {
		if err := s.emailMetrics(ctx, &e); err != nil {
			return "", err
		}
	}
	return e.String(), nil
}

// emailMetrics are all derived from the database, so they survive restarts; every series exists from the start.
func (s *Server) emailMetrics(ctx context.Context, e *exposition) error {
	m, err := s.Notify.Metrics(ctx)
	if err != nil {
		return err
	}
	st := m.Stats
	for _, k := range []string{"scheduled", "manual", "test"} {
		for _, res := range []string{"sent", "failed"} {
			e.add("plugkeeper_emails_total", "Statement and test emails that ended for good, by kind and result.", "counter", []string{"kind", k, "result", res}, st.Final["email:"+k+":"+res])
		}
	}
	e.add("plugkeeper_email_send_errors_total", "Every failed email attempt, temporary ones included.", "counter", nil, st.Final["emailerr"])
	for _, state := range []string{"pending", "failed", "unknown"} {
		e.add("plugkeeper_emails_unresolved", "Statement emails that need attention (tests excluded).", "gauge", []string{"state", state}, st.EmailUnresolved[state])
	}
	last := 0
	if st.LastEmailSent != nil {
		last = int(st.LastEmailSent.Unix())
	}
	e.add("plugkeeper_email_last_success_timestamp_seconds", "Time of the last email that was accepted by the server (0 = never).", "gauge", nil, last)
	if m.NextRun != nil {
		e.add("plugkeeper_email_next_run_timestamp_seconds", "Next scheduled statement run; absent while the schedule is off.", "gauge", nil, m.NextRun.Unix())
	}
	if m.LastDue != nil {
		done := 0
		if m.LastDone {
			done = int(m.LastDue.Unix())
		}
		e.add("plugkeeper_email_last_due_timestamp_seconds", "Latest scheduled statement run time that has passed; absent while the schedule is off.", "gauge", nil, m.LastDue.Unix())
		e.add("plugkeeper_email_last_completed_timestamp_seconds", "The run time of the last completed scheduled run if it is the latest due one, else 0.", "gauge", nil, done)
	}
	cfg := 0
	if m.Configured {
		cfg = 1
	}
	e.add("plugkeeper_email_configured", "1 when SMTP is configured.", "gauge", nil, cfg)
	for _, t := range []string{"email", "webhook"} {
		for _, res := range []string{"sent", "failed"} {
			e.add("plugkeeper_notifications_total", "Notification deliveries that ended for good.", "counter", []string{"channel_type", t, "result", res}, st.Final["notif:"+t+":"+res])
		}
		e.add("plugkeeper_notifications_unresolved", "Notification deliveries that are pending, failed or unknown.", "gauge", []string{"channel_type", t}, st.NotifUnresolved[t])
	}
	return nil
}
